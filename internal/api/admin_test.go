package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/vibed-project/StewarD/internal/consent"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/resolve"
	"github.com/vibed-project/StewarD/internal/store"
)

// raw sends a request with the given auth header and cookie (either may be
// empty) and returns the response.
func (e *env) raw(method, path, body, auth string, cookie *http.Cookie) *http.Response {
	e.t.Helper()
	var r *bytes.Reader
	if body != "" {
		r = bytes.NewReader([]byte(body))
	}
	var req *http.Request
	if r != nil {
		req, _ = http.NewRequest(method, e.srv.URL+path, r)
		req.Header.Set("Content-Type", "application/json")
	} else {
		req, _ = http.NewRequest(method, e.srv.URL+path, nil)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestNewRequiresAToken(t *testing.T) {
	for _, tok := range []string{"", "secret", "stwd_" + strings.Repeat("a", 52)} {
		if _, err := New(nil, "local", tok); err == nil {
			t.Errorf("New accepted token %q", tok)
		}
	}
}

// Every /v1 route needs the admin token; an agent on the same machine
// cannot approve itself over REST (ADR-0008).
func TestAdminTokenRequired(t *testing.T) {
	e := setup(t)
	other, _ := identity.MintAdminToken()
	routes := []struct{ method, path, body string }{
		{"GET", "/v1/entries", ""},
		{"POST", "/v1/entries", `{"scope":"user","category":"style","value":{"text":"x"}}`},
		{"GET", "/v1/ledger", ""},
		{"GET", "/v1/agents", ""},
		{"POST", "/v1/agents", `{"agent_id":"me"}`},
		{"POST", "/v1/keys/K1/approve", ""},
		{"POST", "/v1/grants", `{"agent_id":"me"}`},
		{"POST", "/v1/requests/R1/approve", ""},
		{"DELETE", "/v1/session", ""},
		{"GET", "/v1/nope", ""},
	}
	for _, rt := range routes {
		for name, auth := range map[string]string{
			"none": "", "wrong token": "Bearer " + other, "garbage": "Bearer x", "basic": "Basic " + e.token,
			"token without scheme": e.token,
		} {
			resp := e.raw(rt.method, rt.path, rt.body, auth, nil)
			if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") == "" {
				t.Errorf("%s %s with %s: %d", rt.method, rt.path, name, resp.StatusCode)
			}
		}
		if resp := e.raw(rt.method, rt.path, rt.body, "", &http.Cookie{Name: CookieName, Value: other}); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s with a wrong cookie: %d", rt.method, rt.path, resp.StatusCode)
		}
	}
	if keys, _ := e.st.ListKeys(ctx, "local", ""); len(keys) != 0 {
		t.Errorf("unauthorized calls created keys: %+v", keys)
	}
}

func TestSessionCookie(t *testing.T) {
	e := setup(t)
	for name, body := range map[string]string{
		"wrong token": `{"token":"stwa_` + strings.Repeat("a", 52) + `"}`, "client key": `{"token":"stwd_` + strings.Repeat("a", 52) + `"}`,
		"empty": `{"token":""}`,
	} {
		if resp := e.raw("POST", "/v1/session", body, "", nil); resp.StatusCode != http.StatusUnauthorized || len(resp.Cookies()) != 0 {
			t.Errorf("%s: %d %v", name, resp.StatusCode, resp.Cookies())
		}
	}
	if resp := e.raw("POST", "/v1/session", `{"token":1}`, "", nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad body: %d", resp.StatusCode)
	}

	resp := e.raw("POST", "/v1/session", `{"token":"`+e.token+`"}`, "", nil)
	if resp.StatusCode != http.StatusNoContent || len(resp.Cookies()) != 1 {
		t.Fatalf("login: %d %v", resp.StatusCode, resp.Cookies())
	}
	c := resp.Cookies()[0]
	if c.Name != CookieName || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
		t.Errorf("cookie = %+v", c)
	}
	if r := e.raw("GET", "/v1/agents", "", "", c); r.StatusCode != http.StatusOK {
		t.Errorf("cookie not accepted: %d", r.StatusCode)
	}
	out := e.raw("DELETE", "/v1/session", "", "", c)
	if out.StatusCode != http.StatusNoContent || len(out.Cookies()) != 1 || out.Cookies()[0].MaxAge >= 0 {
		t.Errorf("logout: %d %+v", out.StatusCode, out.Cookies())
	}
}

// The full consent flow over REST, checked against resolve.
func TestConsentFlow(t *testing.T) {
	e := setup(t)
	e.create(entry("user", "boundary", "", "Never push to main."))
	e.create(entry("user", "style", "", "Brief."))
	e.create(entry("user", "context", "", "Berlin."))
	svc := resolve.New(e.st, "local")
	key, _ := identity.MintKey()
	pk, _, err := identity.RegisterStdioKey(ctx, e.st, "local", "claude-code", key, "Claude Code")
	if err != nil {
		t.Fatal(err)
	}
	caller := identity.Caller{AgentID: "claude-code", Key: key}
	decide := func() resolve.View {
		t.Helper()
		v, err := svc.Resolve(ctx, caller, "p")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	var agents struct{ Agents []consent.Agent }
	e.do("GET", "/v1/agents", nil, &agents)
	if len(agents.Agents) != 1 || agents.Agents[0].Status != consent.AgentPending || agents.Agents[0].Keys[0].Fingerprint != pk.Fingerprint ||
		agents.Agents[0].ActiveGrant != nil {
		t.Fatalf("pending agent = %+v", agents.Agents)
	}
	if !strings.Contains(string(mustJSON(t, agents)), pk.Fingerprint) || strings.Contains(string(mustJSON(t, agents)), "key_hash") {
		t.Error("agent JSON must show the fingerprint and never the key hash")
	}

	// Approve with a narrow grant: style only (boundary is always added).
	var approved struct {
		ClientKey store.ClientKey   `json:"client_key"`
		Grant     consent.GrantView `json:"grant"`
	}
	if code := e.do("POST", "/v1/keys/"+pk.ID+"/approve", map[string]any{"grant": map[string]any{"categories": []string{"style"}}}, &approved); code != 200 {
		t.Fatalf("approve: %d", code)
	}
	if approved.ClientKey.Status != store.KeyApproved || !approved.Grant.Active || len(approved.Grant.Categories) != 2 {
		t.Errorf("approved = %+v", approved)
	}
	if v := decide(); v.Access.Decision != ledger.DecisionDelivered || len(v.Entries) != 2 {
		t.Fatalf("after approve: %+v", v)
	}
	if code := e.do("POST", "/v1/keys/"+pk.ID+"/approve", nil, nil); code != http.StatusConflict {
		t.Errorf("approve twice: %d", code)
	}

	// The agent asks for context; approving the request widens the grant.
	req, err := svc.RequestAccess(ctx, caller, []string{"context"}, "time zone")
	if err != nil {
		t.Fatal(err)
	}
	var open struct{ Requests []store.AccessRequest }
	e.do("GET", "/v1/requests?status=open", nil, &open)
	if len(open.Requests) != 1 || open.Requests[0].ID != req.ID {
		t.Fatalf("open requests = %+v", open.Requests)
	}
	var ar struct {
		Request store.AccessRequest `json:"request"`
		Grant   consent.GrantView   `json:"grant"`
	}
	if code := e.do("POST", "/v1/requests/"+req.ID+"/approve", nil, &ar); code != 200 || ar.Request.Status != store.RequestApproved ||
		len(ar.Grant.Categories) != 3 || ar.Grant.ID == approved.Grant.ID {
		t.Fatalf("approve request: %d %+v", code, ar)
	}
	if v := decide(); len(v.Entries) != 3 || v.Access.GrantID != ar.Grant.ID {
		t.Fatalf("after request approval: %+v", v)
	}
	var gs struct{ Grants []consent.GrantView }
	e.do("GET", "/v1/grants?agent=claude-code&include_inactive=true", nil, &gs)
	if len(gs.Grants) != 2 || !gs.Grants[0].Active || gs.Grants[1].Active {
		t.Errorf("grant history = %+v", gs.Grants)
	}
	e.do("GET", "/v1/grants", nil, &gs)
	if len(gs.Grants) != 1 {
		t.Errorf("active grants = %d", len(gs.Grants))
	}

	// Revoking the grant stops the next resolve; a new grant restores it.
	if code := e.do("POST", "/v1/grants/"+ar.Grant.ID+"/revoke", nil, nil); code != 200 {
		t.Fatalf("revoke grant: %d", code)
	}
	if v := decide(); v.Access.Decision != ledger.DecisionDenied {
		t.Fatalf("after grant revoke: %s", v.Access.Decision)
	}
	var ng consent.GrantView
	if code := e.do("POST", "/v1/grants", map[string]any{"agent_id": "claude-code", "scopes": []string{"user"}}, &ng); code != 201 || !ng.Active {
		t.Fatalf("new grant: %d %+v", code, ng)
	}
	if v := decide(); v.Access.Decision != ledger.DecisionDelivered {
		t.Fatalf("after new grant: %s", v.Access.Decision)
	}

	// Revoking the agent revokes its keys and grant.
	var ra consent.Agent
	if code := e.do("POST", "/v1/agents/claude-code/revoke", nil, &ra); code != 200 || ra.Status != consent.AgentRevoked || ra.ActiveGrant != nil {
		t.Fatalf("revoke agent: %d %+v", code, ra)
	}
	if v := decide(); v.Access.Decision != ledger.DecisionDenied || v.IdentityVerified {
		t.Fatalf("after agent revoke: %+v", v.Access)
	}
	if code := e.do("POST", "/v1/grants", map[string]any{"agent_id": "claude-code"}, nil); code != http.StatusNotFound {
		t.Errorf("grant for a revoked agent: %d", code)
	}
}

func TestIssueKeyForHTTPClient(t *testing.T) {
	e := setup(t)
	e.create(entry("user", "style", "", "Brief."))
	var out struct {
		Key       string          `json:"key"`
		ClientKey store.ClientKey `json:"client_key"`
	}
	if code := e.do("POST", "/v1/agents", map[string]any{"agent_id": "cursor"}, &out); code != 201 {
		t.Fatalf("issue: %d", code)
	}
	if !strings.HasPrefix(out.Key, "stwd_") || out.ClientKey.Status != store.KeyApproved || out.ClientKey.Origin != store.KeyOriginIssued {
		t.Fatalf("issued = %+v", out)
	}
	v, err := resolve.New(e.st, "local").Resolve(ctx, identity.Caller{AgentID: "label", AgentFromKey: true, Key: out.Key}, "p")
	if err != nil || v.Access.Decision != ledger.DecisionDelivered || v.AgentID != "cursor" {
		t.Fatalf("resolve with issued key: %+v %v", v, err)
	}
	// The key is shown once: listings never contain it.
	var agents json.RawMessage
	e.do("GET", "/v1/agents", nil, &agents)
	if strings.Contains(string(agents), out.Key) {
		t.Error("agents listing contains the key")
	}
	for _, bad := range []map[string]any{{"agent_id": "a b"}, {"agent_id": ""}, {"agent": "x"}} {
		if code := e.do("POST", "/v1/agents", bad, nil); code != http.StatusBadRequest {
			t.Errorf("issue %v: %d", bad, code)
		}
	}
}

func TestAdminErrors(t *testing.T) {
	e := setup(t)
	key, _ := identity.MintKey()
	k, _, _ := identity.RegisterStdioKey(ctx, e.st, "local", "a", key, "")
	tests := []struct {
		name, method, path string
		body               any
		status             int
		code               string
	}{
		{"approve missing key", "POST", "/v1/keys/nope/approve", nil, 404, "not_found"},
		{"approve with bad grant", "POST", "/v1/keys/" + k.ID + "/approve", map[string]any{"grant": map[string]any{"scopes": []string{"agent:other"}}}, 400, "invalid"},
		{"approve with unknown field", "POST", "/v1/keys/" + k.ID + "/approve", map[string]any{"grnt": map[string]any{}}, 400, "invalid"},
		{"revoke missing key", "POST", "/v1/keys/nope/revoke", nil, 404, "not_found"},
		{"grant for unknown agent", "POST", "/v1/grants", map[string]any{"agent_id": "ghost"}, 404, "not_found"},
		{"grant with bad category", "POST", "/v1/grants", map[string]any{"agent_id": "a", "categories": []string{"mood"}}, 400, "invalid"},
		{"revoke missing grant", "POST", "/v1/grants/nope/revoke", nil, 404, "not_found"},
		{"revoke unknown agent", "POST", "/v1/agents/ghost/revoke", nil, 404, "not_found"},
		{"bad request status filter", "GET", "/v1/requests?status=maybe", nil, 400, "invalid"},
		{"approve missing request", "POST", "/v1/requests/nope/approve", nil, 404, "not_found"},
		{"reject missing request", "POST", "/v1/requests/nope/reject", nil, 404, "not_found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var eb errBody
			if got := e.do(tt.method, tt.path, tt.body, &eb); got != tt.status || eb.Error.Code != tt.code {
				t.Errorf("got %d %q (%s), want %d %q", got, eb.Error.Code, eb.Error.Message, tt.status, tt.code)
			}
		})
	}
	// Approving the key a request came from works through the request.
	if got, _ := e.st.GetKey(ctx, "local", k.ID); got.Status != store.KeyPending {
		t.Fatalf("errors changed the key: %+v", got)
	}
	r, err := resolve.New(e.st, "local").RequestAccess(ctx, identity.Caller{AgentID: "a", Key: key}, []string{"style"}, "x")
	if err != nil {
		t.Fatal(err)
	}
	if code := e.do("POST", "/v1/requests/"+r.ID+"/reject", nil, nil); code != 200 {
		t.Fatalf("reject: %d", code)
	}
	var eb errBody
	if code := e.do("POST", "/v1/requests/"+r.ID+"/approve", nil, &eb); code != 409 || eb.Error.Code != "invalid_state" {
		t.Errorf("approve rejected request: %d %q", code, eb.Error.Code)
	}
	r2, _ := resolve.New(e.st, "local").RequestAccess(ctx, identity.Caller{AgentID: "a", Key: key}, []string{"context"}, "y")
	if code := e.do("POST", "/v1/requests/"+r2.ID+"/approve", nil, nil); code != 200 {
		t.Fatalf("approve request from pending key: %d", code)
	}
	if got, _ := e.st.GetKey(ctx, "local", k.ID); got.Status != store.KeyApproved {
		t.Errorf("request approval did not approve the pending key: %s", got.Status)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
