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
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/proposals"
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

// approvedKey issues an approved key for agent with the default grant.
func approvedKey(t *testing.T, st *sqlite.Store, agent string) string {
	t.Helper()
	key, _, err := identity.IssueKey(ctx, st, "local", agent, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReplaceGrant(ctx, grants.Default(ulid.Make().String(), "local", agent, time.Now())); err != nil {
		t.Fatal(err)
	}
	return key
}

// connect starts a stdio-style server for an approved agent and connects
// an in-memory client.
func connect(t *testing.T, st *sqlite.Store, agent, clientName string) *mcp.ClientSession {
	t.Helper()
	key := ""
	if agent != "" {
		key = approvedKey(t, st, agent)
	}
	return connectWithKey(t, st, agent, key, clientName)
}

func connectWithKey(t *testing.T, st *sqlite.Store, agent, key, clientName string) *mcp.ClientSession {
	t.Helper()
	srv, err := New(resolve.New(st, "local"), proposals.New(st, "local"), StdioCaller(agent, "", key))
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

func TestSurfaceIsExactlyM3(t *testing.T) {
	cs := connect(t, openStore(t), "claude-code", "test")
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	byName := map[string]*mcp.Tool{}
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
		byName[tool.Name] = tool
	}
	if strings.Join(names, ",") != "check_outcome,propose_update,request_access,resolve" {
		t.Fatalf("tools = %v", names)
	}
	for _, n := range []string{"resolve", "check_outcome"} {
		if a := byName[n].Annotations; a == nil || !a.ReadOnlyHint || a.OpenWorldHint == nil || *a.OpenWorldHint {
			t.Errorf("%s annotations = %+v, want read-only, closed world", n, a)
		}
	}
	for _, n := range []string{"request_access", "propose_update"} {
		if a := byName[n].Annotations; a == nil || a.ReadOnlyHint || a.DestructiveHint == nil || *a.DestructiveHint || a.IdempotentHint {
			t.Errorf("%s annotations = %+v", n, a)
		}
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
	for _, want := range []string{"Boundaries (hard constraints", "- Never push to main. [user]", "- Short answers. [user]", `agent "claude-code" (identity verified, decision delivered, key `, cv.AccessEventID} {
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

func TestPendingClientGetsNothingAndIsToldWhatToDo(t *testing.T) {
	st := openStore(t)
	key, _ := identity.MintKey()
	k, _, err := identity.RegisterStdioKey(ctx, st, "local", "new-agent", key, "")
	if err != nil {
		t.Fatal(err)
	}
	cs := connectWithKey(t, st, "new-agent", key, "c")
	res, v := callResolve(t, cs, "p")
	if res.IsError || v.Access.Decision != ledger.DecisionPending || len(v.Entries) != 0 {
		t.Fatalf("result %+v view %+v", res, v)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{"decision pending", identity.FormatFingerprint(k.Fingerprint), "stewardd ui"} {
		if !strings.Contains(text, want) {
			t.Errorf("text missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Never push to main.") {
		t.Error("pending client received entries")
	}
}

func TestRequestAccessTool(t *testing.T) {
	st := openStore(t)
	key, _ := identity.MintKey()
	if _, _, err := identity.RegisterStdioKey(ctx, st, "local", "new-agent", key, ""); err != nil {
		t.Fatal(err)
	}
	cs := connectWithKey(t, st, "new-agent", key, "c")
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "request_access",
		Arguments: map[string]any{"categories": []string{"style", "context"}, "reason": "to match your tone"}})
	if err != nil || res.IsError {
		t.Fatalf("request_access: %+v %v", res, err)
	}
	var out RequestAccessOutput
	b, _ := json.Marshal(res.StructuredContent)
	json.Unmarshal(b, &out)
	if out.Status != "open" || out.RequestID == "" || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, out.RequestID) {
		t.Errorf("output = %+v", out)
	}
	reqs, _ := st.ListRequests(ctx, "local", "")
	if len(reqs) != 1 || reqs[0].AgentID != "new-agent" || reqs[0].Reason != "to match your tone" {
		t.Errorf("stored = %+v", reqs)
	}
	// Still pending: the request granted nothing.
	if _, v := callResolve(t, cs, "p"); v.Access.Decision != ledger.DecisionPending || len(v.Entries) != 0 {
		t.Errorf("after request: %+v", v.Access)
	}

	for _, args := range []map[string]any{
		{"categories": []string{}, "reason": "r"},
		{"categories": []string{"mood"}, "reason": "r"},
		{"categories": []string{"style", "style"}, "reason": "r"},
		{"categories": []string{"style"}, "reason": ""},
		{"categories": []string{"style"}},
	} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "request_access", Arguments: args})
		if err == nil && !res.IsError {
			t.Errorf("args %v accepted", args)
		}
	}
	keyless := connectWithKey(t, st, "nobody", "", "c")
	res, err = keyless.CallTool(ctx, &mcp.CallToolParams{Name: "request_access",
		Arguments: map[string]any{"categories": []string{"style"}, "reason": "r"}})
	if err == nil && !res.IsError {
		t.Error("keyless request accepted")
	}
	if reqs, _ := st.ListRequests(ctx, "local", ""); len(reqs) != 1 {
		t.Errorf("rejected calls stored requests: %d", len(reqs))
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
	cs := connectWithKey(t, st, "", "", "c")
	res, _ := callResolve(t, cs, "p")
	if !res.IsError {
		t.Error("resolve without agent id succeeded")
	}
}

// headerTransport adds caller headers.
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
	srv, err := New(resolve.New(st, "local"), proposals.New(st, "local"), HTTPCaller())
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
	key := approvedKey(t, st, "codex")
	// The agent header is only a label; the key decides the agent.
	cs := connectHTTP(t, ts.URL, http.Header{"Authorization": {"Bearer " + key}, HeaderAgent: {"claims-to-be-claude"}, HeaderWorkspace: {"kontor"}})
	_, v := callResolve(t, cs, "over http")
	if v.AgentID != "codex" || !v.IdentityVerified || v.Access.Decision != ledger.DecisionDelivered || v.WorkspaceID != "kontor" || len(v.Entries) != 2 || v.Entries[1].Value.Text != "Detailed answers." {
		t.Errorf("view = %+v", v)
	}
	evs := events(t, st)
	if len(evs) != 1 || evs[0].Client != "http-client" || evs[0].SessionID == "" || evs[0].WorkspaceID != "kontor" {
		t.Errorf("events = %+v", evs)
	}
}

func TestStreamableHTTPWithoutValidKeyIsDeniedAndRecorded(t *testing.T) {
	st := openStore(t)
	url := httpServer(t, st).URL
	unknown, _ := identity.MintKey()
	for _, tc := range []struct {
		name  string
		h     http.Header
		agent string
	}{
		{"no headers", http.Header{}, UnknownAgent},
		{"label only", http.Header{HeaderAgent: {"codex"}}, "codex"},
		{"bad label", http.Header{HeaderAgent: {"a b"}}, UnknownAgent},
		{"unknown key", http.Header{"Authorization": {"Bearer " + unknown}}, UnknownAgent},
		{"not bearer", http.Header{"Authorization": {"Basic Zm9vOmJhcg=="}, HeaderAgent: {"codex"}}, "codex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, v := callResolve(t, connectHTTP(t, url, tc.h), "p")
			if res.IsError || v.Access.Decision != ledger.DecisionDenied || len(v.Entries) != 0 || v.AgentID != tc.agent {
				t.Errorf("result %+v view %+v", res, v)
			}
		})
	}
	evs := events(t, st)
	if len(evs) != 5 {
		t.Fatalf("recorded %d events, want 5", len(evs))
	}
	if keys, _ := st.ListKeys(ctx, "local", ""); len(keys) != 0 {
		t.Errorf("HTTP registered keys: %+v", keys)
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
	out := Render(resolve.View{AgentID: "a", AccessEventID: "E", Access: resolve.Access{Decision: ledger.DecisionDelivered}, Entries: []resolve.Entry{}})
	if !strings.Contains(out, "has not shared any profile entries") {
		t.Errorf("render = %q", out)
	}
}

func TestRenderWithheld(t *testing.T) {
	w := []resolve.Withheld{{Category: profile.CategoryContext, Scope: "user"}, {Category: profile.CategoryStyle, Scope: "agent:codex"}}
	out := Render(resolve.View{AgentID: "a", AccessEventID: "E", Access: resolve.Access{Decision: ledger.DecisionDelivered},
		Entries: []resolve.Entry{}, Withheld: w})
	if !strings.Contains(out, "Withheld by the organization's policy, not shown to you: context [user], style [agent:codex].") ||
		strings.Contains(out, "has not shared") {
		t.Errorf("render = %q", out)
	}
	if out := Render(resolve.View{AgentID: "a", AccessEventID: "E", Access: resolve.Access{Decision: ledger.DecisionDelivered}, Entries: []resolve.Entry{}}); strings.Contains(out, "Withheld") {
		t.Errorf("without a policy: %q", out)
	}
}

// Team entries name their team, and conflicting ones say so (ADR-0023).
func TestRenderTeams(t *testing.T) {
	out := Render(resolve.View{AgentID: "a", AccessEventID: "E", Access: resolve.Access{Decision: ledger.DecisionDelivered},
		Entries: []resolve.Entry{
			{ID: "P", Version: 1, Scope: profile.TeamScope(), Category: profile.CategoryStyle, Key: "tone", Value: profile.Value{Text: "Terse."}, TeamID: "platform", Conflict: []string{"D"}},
			{ID: "D", Version: 2, Scope: profile.TeamScope(), Category: profile.CategoryStyle, Key: "tone", Value: profile.Value{Text: "Friendly."}, TeamID: "data", Conflict: []string{"P"}},
			{ID: "U", Version: 1, Scope: profile.UserScope(), Category: profile.CategoryContext, Value: profile.Value{Text: "Go."}},
		}})
	for _, want := range []string{
		"- Terse. [team platform] (id P, version 1)\n  Conflicts with D from another of the user's teams; the user has not said which applies.\n",
		"- Friendly. [team data] (id D, version 2)\n  Conflicts with P",
		"- Go. [user] (id U, version 1)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("render lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "Conflicts") != 2 {
		t.Errorf("render = %s", out)
	}
}
