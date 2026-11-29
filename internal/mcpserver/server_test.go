package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/resolve"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

var ctx = context.Background()

func openStore(t *testing.T) *sqlite.Store {
	t.Helper()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "steward.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	add := func(s profile.Scope, c profile.Category, key, text string) {
		if _, err := st.CreateEntry(ctx, "local", profile.Entry{Scope: s, Category: c, Key: key,
			Value: profile.Value{Text: text}, Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser}); err != nil {
			t.Fatal(err)
		}
	}
	add(profile.UserScope(), profile.CategoryBoundary, "git.push_main", "Never push to main.")
	add(profile.UserScope(), profile.CategoryStyle, "length", "Short answers.")
	add(profile.AgentScope("codex"), profile.CategoryStyle, "length", "Detailed answers.")
	return st
}

// connect starts a stdio-style server for agent and connects an in-memory client.
func connect(t *testing.T, st *sqlite.Store, agent, clientName string) *mcp.ClientSession {
	t.Helper()
	srv, err := New(resolve.New(st, "local"), StdioCaller(agent, ""))
	if err != nil {
		t.Fatal(err)
	}
	ct, sTr := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, sTr, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: clientName, Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func callResolve(t *testing.T, cs *mcp.ClientSession, purpose string) (*mcp.CallToolResult, resolve.View) {
	t.Helper()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "resolve", Arguments: map[string]any{"purpose": purpose}})
	if err != nil {
		t.Fatal(err)
	}
	var v resolve.View
	if !res.IsError {
		b, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatalf("structured content: %v (%s)", err, b)
		}
	}
	return res, v
}

func events(t *testing.T, st *sqlite.Store) []ledger.Event {
	t.Helper()
	evs, err := st.ListEvents(ctx, "local", store.LedgerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func TestSurfaceIsExactlyM1(t *testing.T) {
	cs := connect(t, openStore(t), "claude-code", "test")
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 1 || tools.Tools[0].Name != "resolve" {
		t.Fatalf("tools = %+v, want only resolve", tools.Tools)
	}
	if a := tools.Tools[0].Annotations; a == nil || !a.ReadOnlyHint {
		t.Errorf("resolve annotations = %+v, want read-only", a)
	}
	res, err := cs.ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Resources) != 1 || res.Resources[0].URI != ResolvedURI || res.Resources[0].MIMEType != "application/json" {
		t.Fatalf("resources = %+v", res.Resources)
	}
	if ins := cs.InitializeResult().Instructions; !strings.Contains(ins, "resolve") {
		t.Errorf("instructions = %q", ins)
	}
}

func TestTwoClientsOverMCP(t *testing.T) {
	st := openStore(t)
	claude := connect(t, st, "claude-code", "Claude Code")
	codex := connect(t, st, "codex", "codex-cli")

	cres, cv := callResolve(t, claude, "write release notes")
	_, xv := callResolve(t, codex, "review a PR")

	if len(cv.Entries) != 2 || cv.Entries[1].Value.Text != "Short answers." {
		t.Errorf("claude-code view = %+v", cv.Entries)
	}
	if len(xv.Entries) != 2 || xv.Entries[1].Value.Text != "Detailed answers." {
		t.Errorf("codex view = %+v", xv.Entries)
	}
	text := cres.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{"Boundaries (hard constraints", "- Never push to main. [user]", "- Short answers. [user]", `agent "claude-code" (identity unverified)`, cv.AccessEventID} {
		if !strings.Contains(text, want) {
			t.Errorf("text content missing %q:\n%s", want, text)
		}
	}

	evs := events(t, st)
	if len(evs) != 2 {
		t.Fatalf("events = %d", len(evs))
	}
	if evs[0].AgentID != "claude-code" || evs[0].Client != "Claude Code" || evs[0].Purpose != "write release notes" || evs[0].SessionID == "" {
		t.Errorf("claude-code event = %+v", evs[0])
	}
	if evs[1].AgentID != "codex" || evs[1].Client != "codex-cli" || evs[1].SessionID == evs[0].SessionID {
		t.Errorf("codex event = %+v", evs[1])
	}
	if len(evs[1].Entries) != 2 || evs[1].Entries[1].ID != xv.Entries[1].ID {
		t.Errorf("codex event entries = %+v", evs[1].Entries)
	}
}

func TestStdioSessionIDIsStablePerProcess(t *testing.T) {
	st := openStore(t)
	cs := connect(t, st, "claude-code", "c")
	callResolve(t, cs, "a")
	callResolve(t, cs, "b")
	if evs := events(t, st); evs[0].SessionID != evs[1].SessionID {
		t.Errorf("session ids differ within one process: %q, %q", evs[0].SessionID, evs[1].SessionID)
	}
}

func TestResourceReadIsRecorded(t *testing.T) {
	st := openStore(t)
	cs := connect(t, st, "codex", "c")
	res, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: ResolvedURI})
	if err != nil {
		t.Fatal(err)
	}
	var v resolve.View
	if err := json.Unmarshal([]byte(res.Contents[0].Text), &v); err != nil {
		t.Fatal(err)
	}
	evs := events(t, st)
	if len(evs) != 1 || evs[0].Purpose != resolve.PurposeResourceRead || evs[0].ID != v.AccessEventID || len(v.Entries) != 2 {
		t.Errorf("view %+v, events %+v", v, evs)
	}
}

func TestInvalidPurposeIsAToolErrorAndNotRecorded(t *testing.T) {
	st := openStore(t)
	cs := connect(t, st, "claude-code", "c")
	for _, args := range []map[string]any{{"purpose": ""}, {"purpose": "   "}, {}, {"purpose": strings.Repeat("x", 300)}} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "resolve", Arguments: args})
		if err == nil && !res.IsError {
			t.Errorf("args %v accepted", args)
		}
	}
	if evs := events(t, st); len(evs) != 0 {
		t.Errorf("recorded %d events", len(evs))
	}
}

func TestStdioWithoutAgentFails(t *testing.T) {
	st := openStore(t)
	cs := connect(t, st, "", "c")
	res, _ := callResolve(t, cs, "p")
	if !res.IsError {
		t.Error("resolve without agent id succeeded")
	}
}

// headerTransport adds the self-reported caller headers.
type headerTransport struct {
	h    http.Header
	base http.RoundTripper
}

func (h headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range h.h {
		r.Header[k] = v
	}
	return h.base.RoundTrip(r)
}

func httpServer(t *testing.T, st *sqlite.Store) *httptest.Server {
	t.Helper()
	srv, err := New(resolve.New(st, "local"), HTTPCaller())
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(HTTPHandler(srv))
	t.Cleanup(ts.Close)
	return ts
}

func connectHTTP(t *testing.T, url string, h http.Header) *mcp.ClientSession {
	t.Helper()
	tr := &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: &http.Client{Transport: headerTransport{h, http.DefaultTransport}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "http-client", Version: "1"}, nil).Connect(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func TestStreamableHTTP(t *testing.T) {
	st := openStore(t)
	ts := httpServer(t, st)
	cs := connectHTTP(t, ts.URL, http.Header{HeaderAgent: {"codex"}, HeaderWorkspace: {"kontor"}})
	_, v := callResolve(t, cs, "over http")
	if v.AgentID != "codex" || v.WorkspaceID != "kontor" || len(v.Entries) != 2 || v.Entries[1].Value.Text != "Detailed answers." {
		t.Errorf("view = %+v", v)
	}
	evs := events(t, st)
	if len(evs) != 1 || evs[0].Client != "http-client" || evs[0].SessionID == "" || evs[0].WorkspaceID != "kontor" {
		t.Errorf("events = %+v", evs)
	}
}

func TestStreamableHTTPRequiresAgentHeader(t *testing.T) {
	st := openStore(t)
	cs := connectHTTP(t, httpServer(t, st).URL, http.Header{})
	res, _ := callResolve(t, cs, "p")
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, HeaderAgent) {
		t.Errorf("result = %+v", res)
	}
	if evs := events(t, st); len(evs) != 0 {
		t.Errorf("recorded %d events", len(evs))
	}
}

// A web page in the user's browser must not be able to call the local server.
func TestStreamableHTTPRejectsCrossOriginBrowserRequests(t *testing.T) {
	ts := httpServer(t, openStore(t))
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"evil","version":"1"}}}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set(HeaderAgent, "claude-code")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-origin request status = %d, want 403", resp.StatusCode)
	}
}

func TestEmbeddedSchemaMatchesSpec(t *testing.T) {
	spec, err := os.ReadFile("../../spec/resolved-view.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(spec, resolvedViewSchemaJSON) {
		t.Error("internal/mcpserver/resolved-view.schema.json differs from spec/resolved-view.schema.json; copy the spec file")
	}
}

func TestRenderEmptyProfile(t *testing.T) {
	out := Render(resolve.View{AgentID: "a", AccessEventID: "E", Entries: []resolve.Entry{}})
	if !strings.Contains(out, "has not shared any profile entries") {
		t.Errorf("render = %q", out)
	}
}
