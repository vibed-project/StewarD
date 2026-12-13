// Package mcpremote is the stdio side of `stewardd mcp --remote`: it
// relays newline-delimited JSON-RPC between a stdio MCP client and a
// shared StewarD's streamable HTTP endpoint (spec/mcp.md, ADR-0014). It
// never opens a database and never creates a key: the client key is one
// the user issued in the web UI.
package mcpremote

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
)

// MaxMessage caps one message in either direction.
const MaxMessage = 4 << 20

// Proxy relays one MCP session.
type Proxy struct {
	Endpoint  string // https://host/mcp
	Key       string // client key, sent as the bearer
	Workspace string // optional X-Steward-Workspace
	Client    *http.Client
	// Errors receives diagnostics; stdout carries only the protocol.
	Errors io.Writer

	mu        sync.Mutex
	session   string
	protocol  string
	writeMu   sync.Mutex
	errWriter io.Writer
}

// message is just enough of a JSON-RPC message to route it.
type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
}

// Run relays until in ends or ctx is done. Messages are sent in order,
// one HTTP request each; StewarD's tools answer quickly, so there is no
// need to overlap them.
func (p *Proxy) Run(ctx context.Context, in io.Reader, out io.Writer) error {
	if p.Client == nil {
		p.Client = http.DefaultClient
	}
	p.errWriter = p.Errors
	if p.errWriter == nil {
		p.errWriter = io.Discard
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64<<10), MaxMessage)
	defer p.end()
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil
		}
		if err := p.send(ctx, line, out); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// send posts one message and writes what comes back. A failed HTTP
// exchange becomes a JSON-RPC error for a request, so the client sees why.
func (p *Proxy) send(ctx context.Context, line []byte, out io.Writer) error {
	var m message
	if err := json.Unmarshal(line, &m); err != nil {
		fmt.Fprintf(p.errWriter, "stewardd: ignoring a line that is not a JSON-RPC message: %v\n", err)
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Endpoint, bytes.NewReader(line))
	if err != nil {
		return err
	}
	p.headers(req)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := p.Client.Do(req)
	if err != nil {
		return p.fail(out, m, fmt.Sprintf("cannot reach StewarD at %s: %v", p.Endpoint, err))
	}
	defer resp.Body.Close()
	if id := resp.Header.Get("Mcp-Session-Id"); id != "" {
		p.mu.Lock()
		p.session = id
		p.mu.Unlock()
	}
	if resp.StatusCode == http.StatusAccepted {
		return nil
	}
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		msg := fmt.Sprintf("StewarD answered %s: %s", resp.Status, strings.TrimSpace(string(b)))
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			msg += " (check the key file and that the key is not revoked)"
		}
		return p.fail(out, m, msg)
	}
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch ct {
	case "application/json":
		b, err := io.ReadAll(io.LimitReader(resp.Body, MaxMessage+1))
		if err != nil {
			return p.fail(out, m, "reading StewarD's answer: "+err.Error())
		}
		return p.deliver(out, m, b)
	case "text/event-stream":
		return p.events(out, m, resp.Body)
	default:
		return p.fail(out, m, "StewarD answered with content type "+ct)
	}
}

func (p *Proxy) headers(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+p.Key)
	if p.Workspace != "" {
		req.Header.Set("X-Steward-Workspace", p.Workspace)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.session != "" {
		req.Header.Set("Mcp-Session-Id", p.session)
	}
	if p.protocol != "" {
		req.Header.Set("Mcp-Protocol-Version", p.protocol)
	}
}

// events writes each SSE event's data as one message.
func (p *Proxy) events(out io.Writer, m message, body io.Reader) error {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), MaxMessage)
	var data bytes.Buffer
	flush := func() error {
		if data.Len() == 0 {
			return nil
		}
		defer data.Reset()
		return p.deliver(out, m, data.Bytes())
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if err := flush(); err != nil {
				return err
			}
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := flush(); err != nil {
		return err
	}
	if err := sc.Err(); err != nil {
		return p.fail(out, m, "reading StewarD's event stream: "+err.Error())
	}
	return nil
}

// deliver writes one message compacted to a single line, and remembers
// the protocol version from the initialize result.
func (p *Proxy) deliver(out io.Writer, sent message, b []byte) error {
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		return p.fail(out, sent, "StewarD sent invalid JSON")
	}
	if sent.Method == "initialize" {
		var r struct {
			Result struct {
				ProtocolVersion string `json:"protocolVersion"`
			} `json:"result"`
		}
		if json.Unmarshal(buf.Bytes(), &r) == nil && r.Result.ProtocolVersion != "" {
			p.mu.Lock()
			p.protocol = r.Result.ProtocolVersion
			p.mu.Unlock()
		}
	}
	buf.WriteByte('\n')
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, err := out.Write(buf.Bytes())
	return err
}

// fail reports msg on stderr and, for a request, as its JSON-RPC error.
func (p *Proxy) fail(out io.Writer, m message, msg string) error {
	fmt.Fprintf(p.errWriter, "stewardd: %s\n", msg)
	if len(m.ID) == 0 || m.Method == "" {
		return nil
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID,
		"error": map[string]any{"code": -32603, "message": msg}})
	return p.deliver(out, message{}, b)
}

// end closes the session on the server, best effort.
func (p *Proxy) end() {
	p.mu.Lock()
	id := p.session
	p.mu.Unlock()
	if id == "" {
		return
	}
	req, err := http.NewRequest(http.MethodDelete, p.Endpoint, nil)
	if err != nil {
		return
	}
	p.headers(req)
	if resp, err := p.Client.Do(req); err == nil {
		resp.Body.Close()
	}
}
