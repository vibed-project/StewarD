package mcpremote

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/mcpserver"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/proposals"
	"github.com/vibed-project/StewarD/internal/resolve"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

var ctx = context.Background()

// server is a shared-mode StewarD with one user whose agent holds key.
func server(t *testing.T) (url, key string) {
	t.Helper()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "steward.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	owner := identity.UserOwnerID("https://idp", "ada")
	if _, err := st.UpsertUser(ctx, store.User{OwnerID: owner, Issuer: "https://idp", Subject: "ada", Name: "Ada"}); err != nil {
		t.Fatal(err)
	}
	key, _, err = identity.IssueKey(ctx, st, owner, "claude-code", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReplaceGrant(ctx, grants.Default(ulid.Make().String(), owner, "claude-code", time.Now())); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateEntry(ctx, owner, profile.Entry{Scope: profile.WorkspaceScope("steward"), Category: profile.CategoryStyle,
		Key: "tone", Value: profile.Value{Text: "Terse in this repo."}, Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser}); err != nil {
		t.Fatal(err)
	}
	srv, err := mcpserver.New(resolve.NewShared(st, nil), proposals.NewShared(st, nil), mcpserver.HTTPCaller())
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(mcpserver.SharedHTTPHandler(srv))
	t.Cleanup(hs.Close)
	return hs.URL, key
}

// connect runs a Proxy between an SDK client (over pipes, as a stdio
// client would) and url.
func connect(t *testing.T, p *Proxy) (*mcp.ClientSession, chan error) {
	t.Helper()
	toProxy, clientOut := io.Pipe()
	clientIn, fromProxy := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := p.Run(ctx, toProxy, fromProxy)
		fromProxy.Close()
		done <- err
	}()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "stdio-client", Version: "1"}, nil).
		Connect(ctx, &mcp.IOTransport{Reader: clientIn, Writer: clientOut}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return cs, done
}

func TestProxyRelaysASession(t *testing.T) {
	url, key := server(t)
	var stderr bytes.Buffer
	cs, done := connect(t, &Proxy{Endpoint: url, Key: key, Workspace: "steward", Errors: &stderr})
	tools, err := cs.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 4 {
		t.Fatalf("tools = %+v, %v", tools, err)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "resolve", Arguments: map[string]any{"purpose": "test"}})
	if err != nil || res.IsError {
		t.Fatalf("resolve: %+v %v", res, err)
	}
	b, _ := json.Marshal(res.StructuredContent)
	var v resolve.View
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	if v.AgentID != "claude-code" || v.Access.Decision != "delivered" || len(v.Entries) != 1 || v.Entries[0].Value.Text != "Terse in this repo." {
		t.Errorf("view = %+v", v)
	}
	cs.Close()
	if err := <-done; err != nil {
		t.Errorf("proxy: %v", err)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr: %s", stderr.String())
	}
}

// A wrong key reaches the client as a denied view, as over HTTP; a dead
// endpoint as a JSON-RPC error that says why.
func TestProxyFailures(t *testing.T) {
	url, _ := server(t)
	bad, _ := identity.MintKey()
	cs, _ := connect(t, &Proxy{Endpoint: url, Key: bad})
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "resolve", Arguments: map[string]any{"purpose": "test"}})
	if err != nil || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "not recorded") {
		t.Errorf("unknown key: %+v %v", res, err)
	}
	cs.Close()

	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	var stderr bytes.Buffer
	toProxy := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n")
	var out bytes.Buffer
	if err := (&Proxy{Endpoint: dead.URL, Key: bad, Errors: &stderr}).Run(ctx, toProxy, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"id":1`) || !strings.Contains(out.String(), "cannot reach StewarD") || !strings.Contains(stderr.String(), "cannot reach") {
		t.Errorf("out = %s, stderr = %s", out.String(), stderr.String())
	}
}
