package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibed-project/StewarD/internal/consent"
	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/resolve"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

var ctx = context.Background()

type env struct {
	t     *testing.T
	st    *sqlite.Store
	srv   *httptest.Server
	token string
}

func setup(t *testing.T) *env {
	t.Helper()
	var mu sync.Mutex
	now := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	tick := func() time.Time { // advances one second per call
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Second)
		return now
	}
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "steward.db"), sqlite.Options{Now: tick})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	token, _ := identity.MintAdminToken()
	h, err := New(st, "local", token)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Guard(h))
	t.Cleanup(srv.Close)
	return &env{t: t, st: st, srv: srv, token: token}
}

// do sends a request and decodes the JSON response into out (if non-nil).
func (e *env) do(method, path string, body any, out any) int {
	e.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+e.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			e.t.Fatalf("%s %s: decode: %v", method, path, err)
		}
	}
	return resp.StatusCode
}

type errBody struct {
	Error struct{ Code, Message string } `json:"error"`
}

func (e *env) create(in map[string]any) profile.Entry {
	e.t.Helper()
	var out profile.Entry
	if code := e.do("POST", "/v1/entries", in, &out); code != http.StatusCreated {
		e.t.Fatalf("create %v: status %d", in, code)
	}
	return out
}

func entry(scope, cat, key, text string) map[string]any {
	m := map[string]any{"scope": scope, "category": cat, "value": map[string]any{"text": text}}
	if key != "" {
		m["key"] = key
	}
	return m
}

func TestEntryLifecycle(t *testing.T) {
	e := setup(t)
	created := e.create(entry("user", "boundary", "git.push_main", "Never push to main."))
	if created.Version != 1 || created.Source != profile.SourceUser || created.Sensitivity != profile.SensitivityNormal {
		t.Fatalf("created = %+v", created)
	}

	var got profile.Entry
	if code := e.do("GET", "/v1/entries/"+created.ID, nil, &got); code != 200 || got.ID != created.ID {
		t.Fatalf("get: %d %+v", code, got)
	}

	upd := entry("agent:claude-code", "boundary", "git.push_main", "Never push to main or release branches.")
	upd["version"] = 1
	var updated profile.Entry
	if code := e.do("PUT", "/v1/entries/"+created.ID, upd, &updated); code != 200 || updated.Version != 2 || updated.Scope != profile.AgentScope("claude-code") {
		t.Fatalf("update: %d %+v", code, updated)
	}

	var v1 profile.Entry
	if code := e.do("GET", "/v1/entries/"+created.ID+"/versions/1", nil, &v1); code != 200 || v1.Value.Text != "Never push to main." {
		t.Fatalf("version 1: %d %+v", code, v1)
	}

	var deleted profile.Entry
	if code := e.do("DELETE", "/v1/entries/"+created.ID+"?version=2", nil, &deleted); code != 200 || !deleted.Deleted() || deleted.Version != 3 {
		t.Fatalf("delete: %d %+v", code, deleted)
	}

	var list struct{ Entries []profile.Entry }
	e.do("GET", "/v1/entries", nil, &list)
	if len(list.Entries) != 0 {
		t.Errorf("list after delete = %+v", list.Entries)
	}
	e.do("GET", "/v1/entries?include_deleted=true", nil, &list)
	if len(list.Entries) != 1 {
		t.Errorf("list include_deleted = %+v", list.Entries)
	}
}

func TestEntryErrors(t *testing.T) {
	e := setup(t)
	existing := e.create(entry("user", "style", "tone", "Brief."))
	org, err := e.st.CreateEntry(ctx, "local", profile.Entry{Scope: profile.OrgScope(), Category: profile.CategoryBoundary,
		Value: profile.Value{Text: "org rule"}, Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser})
	if err != nil {
		t.Fatal(err)
	}
	withVersion := func(m map[string]any, v int) map[string]any { m["version"] = v; return m }

	tests := []struct {
		name, method, path string
		body               any
		raw                string // sent instead of body when set
		contentType        string
		wantStatus         int
		wantCode           string
	}{
		{name: "unknown category", method: "POST", path: "/v1/entries", body: entry("user", "mood", "", "x"), wantStatus: 400, wantCode: "invalid"},
		{name: "bad scope", method: "POST", path: "/v1/entries", body: entry("user:x", "style", "", "x"), wantStatus: 400, wantCode: "invalid"},
		{name: "org scope not editable", method: "POST", path: "/v1/entries", body: entry("org", "boundary", "", "x"), wantStatus: 400, wantCode: "scope_not_editable"},
		{name: "team scope not editable", method: "POST", path: "/v1/entries", body: entry("team", "style", "", "x"), wantStatus: 400, wantCode: "scope_not_editable"},
		{name: "empty text", method: "POST", path: "/v1/entries", body: entry("user", "style", "", ""), wantStatus: 400, wantCode: "invalid"},
		{name: "duplicate key", method: "POST", path: "/v1/entries", body: entry("user", "style", "tone", "Long."), wantStatus: 409, wantCode: "duplicate_key"},
		{name: "version on create", method: "POST", path: "/v1/entries", body: withVersion(entry("user", "style", "", "x"), 1), wantStatus: 400, wantCode: "invalid"},
		{name: "unknown field", method: "POST", path: "/v1/entries", raw: `{"scope":"user","category":"style","value":{"text":"x"},"source":"agent_proposal:evil"}`, wantStatus: 400, wantCode: "invalid"},
		{name: "schema not accepted", method: "POST", path: "/v1/entries", raw: `{"scope":"user","category":"style","value":{"text":"x"},"schema":{}}`, wantStatus: 400, wantCode: "invalid"},
		{name: "two objects", method: "POST", path: "/v1/entries", raw: `{"scope":"user","category":"style","value":{"text":"x"}} {}`, wantStatus: 400, wantCode: "invalid"},
		{name: "oversized body", method: "POST", path: "/v1/entries", raw: `{"scope":"user","category":"style","value":{"text":"` + strings.Repeat("x", MaxBodyBytes) + `"}}`, wantStatus: 400, wantCode: "invalid"},
		{name: "form content type", method: "POST", path: "/v1/entries", raw: `scope=user`, contentType: "application/x-www-form-urlencoded", wantStatus: 415, wantCode: "unsupported_media_type"},
		{name: "get missing", method: "GET", path: "/v1/entries/nope", wantStatus: 404, wantCode: "not_found"},
		{name: "missing version", method: "GET", path: "/v1/entries/" + existing.ID + "/versions/9", wantStatus: 404, wantCode: "not_found"},
		{name: "bad version path", method: "GET", path: "/v1/entries/" + existing.ID + "/versions/x", wantStatus: 400, wantCode: "invalid"},
		{name: "update without version", method: "PUT", path: "/v1/entries/" + existing.ID, body: entry("user", "style", "tone", "x"), wantStatus: 400, wantCode: "invalid"},
		{name: "update stale version", method: "PUT", path: "/v1/entries/" + existing.ID, body: withVersion(entry("user", "style", "tone", "x"), 7), wantStatus: 409, wantCode: "version_conflict"},
		{name: "update into org", method: "PUT", path: "/v1/entries/" + existing.ID, body: withVersion(entry("org", "style", "tone", "x"), 1), wantStatus: 400, wantCode: "scope_not_editable"},
		{name: "update org entry", method: "PUT", path: "/v1/entries/" + org.ID, body: withVersion(entry("user", "boundary", "", "weakened"), 1), wantStatus: 400, wantCode: "scope_not_editable"},
		{name: "delete org entry", method: "DELETE", path: "/v1/entries/" + org.ID + "?version=1", wantStatus: 400, wantCode: "scope_not_editable"},
		{name: "delete without version", method: "DELETE", path: "/v1/entries/" + existing.ID, wantStatus: 400, wantCode: "invalid"},
		{name: "delete missing", method: "DELETE", path: "/v1/entries/nope?version=1", wantStatus: 404, wantCode: "not_found"},
		{name: "bad include_deleted", method: "GET", path: "/v1/entries?include_deleted=maybe", wantStatus: 400, wantCode: "invalid"},
		{name: "bad from", method: "GET", path: "/v1/ledger?from=yesterday", wantStatus: 400, wantCode: "invalid"},
		{name: "half a head", method: "GET", path: "/v1/ledger/verify?head_seq=3", wantStatus: 400, wantCode: "invalid"},
		{name: "unknown endpoint", method: "GET", path: "/v1/nope", wantStatus: 404, wantCode: "not_found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var r io.Reader
			ct := tt.contentType
			switch {
			case tt.raw != "":
				r = strings.NewReader(tt.raw)
			case tt.body != nil:
				b, _ := json.Marshal(tt.body)
				r = bytes.NewReader(b)
			}
			if r != nil && ct == "" {
				ct = "application/json"
			}
			req, _ := http.NewRequest(tt.method, e.srv.URL+tt.path, r)
			if ct != "" {
				req.Header.Set("Content-Type", ct)
			}
			req.Header.Set("Authorization", "Bearer "+e.token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			var eb errBody
			json.NewDecoder(resp.Body).Decode(&eb)
			if resp.StatusCode != tt.wantStatus || eb.Error.Code != tt.wantCode {
				t.Errorf("got %d %q (%s), want %d %q", resp.StatusCode, eb.Error.Code, eb.Error.Message, tt.wantStatus, tt.wantCode)
			}
		})
	}
	// Nothing above changed the existing entries.
	if got, _ := e.st.GetEntry(ctx, "local", existing.ID); got.Version != 1 {
		t.Errorf("existing entry changed: %+v", got)
	}
	if got, _ := e.st.GetEntry(ctx, "local", org.ID); got.Version != 1 || got.Deleted() {
		t.Errorf("org entry changed: %+v", got)
	}
}

func seedReads(t *testing.T, e *env) (profile.Entry, profile.Entry) {
	t.Helper()
	a := e.create(entry("user", "style", "tone", "Brief."))
	b := e.create(entry("agent:codex", "preference", "", "Go."))
	svc := resolve.New(e.st, "local")
	keys := map[string]string{}
	for _, agent := range []string{"claude-code", "codex"} {
		k, _, err := identity.IssueKey(ctx, e.st, "local", agent, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.ReplaceGrant(ctx, grants.Default("G-"+agent, "local", agent, time.Now())); err != nil {
			t.Fatal(err)
		}
		keys[agent] = k
	}
	for _, c := range []identity.Caller{
		{AgentID: "claude-code", Client: "Claude Code", SessionID: "s1", Key: keys["claude-code"]},
		{AgentID: "codex", Client: "codex-cli", SessionID: "s2", Key: keys["codex"]},
		{AgentID: "claude-code", Client: "Claude Desktop", SessionID: "s3", Key: keys["claude-code"]},
	} {
		if _, err := svc.Resolve(ctx, c, "task"); err != nil {
			t.Fatal(err)
		}
	}
	return a, b
}

func TestLedgerEndpoints(t *testing.T) {
	e := setup(t)
	_, codexOnly := seedReads(t, e)

	var all struct{ Events []ledger.Event }
	if code := e.do("GET", "/v1/ledger", nil, &all); code != 200 || len(all.Events) != 3 {
		t.Fatalf("ledger: %d, %d events", code, len(all.Events))
	}
	var f struct{ Events []ledger.Event }
	e.do("GET", "/v1/ledger?agent=claude-code", nil, &f)
	if len(f.Events) != 2 {
		t.Errorf("agent filter: %d events", len(f.Events))
	}
	e.do("GET", "/v1/ledger?entry="+codexOnly.ID, nil, &f)
	if len(f.Events) != 1 || f.Events[0].AgentID != "codex" {
		t.Errorf("entry filter: %+v", f.Events)
	}
	from := all.Events[1].TS.Format(time.RFC3339Nano)
	e.do("GET", "/v1/ledger?from="+url.QueryEscape(from), nil, &f)
	if len(f.Events) != 2 {
		t.Errorf("from filter: %d events", len(f.Events))
	}

	var r ledger.Result
	if code := e.do("GET", "/v1/ledger/verify", nil, &r); code != 200 || !r.OK || r.Head.Seq != 3 {
		t.Fatalf("verify: %d %+v", code, r)
	}
	e.do("GET", "/v1/ledger/verify?head_seq=5&head_hash="+strings.Repeat("a", 64), nil, &r)
	if r.OK {
		t.Error("verify against a later recorded head succeeded on a shorter chain")
	}
}

func TestAgentsEndpoint(t *testing.T) {
	e := setup(t)
	seedReads(t, e)
	var out struct{ Agents []consent.Agent }
	if code := e.do("GET", "/v1/agents", nil, &out); code != 200 || len(out.Agents) != 2 {
		t.Fatalf("agents: %d %+v", code, out.Agents)
	}
	c := out.Agents[0] // most recently seen first
	if c.AgentID != "claude-code" || c.Reads != 2 || strings.Join(c.Clients, ",") != "Claude Code,Claude Desktop" || !c.IdentityVerified {
		t.Errorf("claude-code = %+v", c)
	}
	if out.Agents[1].AgentID != "codex" || out.Agents[1].Reads != 1 {
		t.Errorf("codex = %+v", out.Agents[1])
	}
}

func TestEmptyListsAreArrays(t *testing.T) {
	e := setup(t)
	for path, key := range map[string]string{"/v1/entries": "entries", "/v1/ledger": "events", "/v1/agents": "agents"} {
		var m map[string]json.RawMessage
		e.do("GET", path, nil, &m)
		if string(m[key]) != "[]" {
			t.Errorf("%s %s = %s, want []", path, key, m[key])
		}
	}
}

func TestGuard(t *testing.T) {
	e := setup(t)
	tests := []struct {
		name       string
		method     string
		host       string
		headers    map[string]string
		wantStatus int
	}{
		{"loopback GET", "GET", "", nil, 200},
		{"localhost host", "GET", "localhost:7474", nil, 200},
		{"ipv6 loopback host", "GET", "[::1]:7474", nil, 200},
		{"DNS rebinding host", "GET", "evil.example:7474", nil, 403},
		{"LAN host", "GET", "192.168.1.10:7474", nil, 403},
		{"cross-site POST", "POST", "", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}, 403},
		{"cross-origin POST without fetch metadata", "POST", "", map[string]string{"Origin": "https://evil.example"}, 403},
		{"same-origin POST", "POST", "", map[string]string{"Sec-Fetch-Site": "same-origin"}, 201},
		{"cross-site GET is a safe method", "GET", "", map[string]string{"Sec-Fetch-Site": "cross-site"}, 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var body io.Reader
			if tt.method == "POST" {
				b, _ := json.Marshal(entry("user", "style", "", "x"))
				body = bytes.NewReader(b)
			}
			path := "/v1/entries"
			req, _ := http.NewRequest(tt.method, e.srv.URL+path, body)
			if tt.host != "" {
				req.Host = tt.host
			}
			if body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			req.Header.Set("Authorization", "Bearer "+e.token)
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tt.wantStatus {
				t.Errorf("status = %d, want %d", resp.StatusCode, tt.wantStatus)
			}
		})
	}
}

func TestLoopbackHost(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost": true, "LOCALHOST:1": true, "localhost.": true, "127.0.0.1": true, "127.0.0.2:80": true,
		"[::1]:80": true, "::1": true, "": false, "evil.example": false, "localhost.evil.example": false,
		"0.0.0.0": false, "10.0.0.1:80": false,
	} {
		if got := loopbackHost(host); got != want {
			t.Errorf("loopbackHost(%q) = %v, want %v", host, got, want)
		}
	}
}
