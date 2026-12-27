package api

import (
	"aidanwoods.dev/go-paseto"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibed-project/StewarD/internal/auth"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/oidcfake"
	"github.com/vibed-project/StewarD/internal/resolve"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

const publicHost = "steward.example.org"

var sharedRoles = identity.RoleConfig{
	OrgAdmin: []string{"steward-admins"},
	Teams: map[string]identity.TeamGroups{
		"platform": {Members: []string{"team-platform"}, Admins: []string{"team-platform-leads"}},
		"data":     {Members: []string{"team-data"}},
	},
}

type sharedAPI struct {
	idp *oidcfake.Server
	st  *sqlite.Store
	srv *httptest.Server
}

func setupSharedAPI(t *testing.T) sharedAPI { return setupSharedAPIWith(t, nil) }

// setupSharedAPIWith trusts the hiveD issuers of runs.
func setupSharedAPIWith(t *testing.T, runs *identity.RunTokens) sharedAPI {
	t.Helper()
	idp := oidcfake.New("steward", "s3cret")
	t.Cleanup(idp.Close)
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "steward.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	login, err := auth.NewLogin(ctx, auth.Config{Issuer: idp.URL, ClientID: "steward", ClientSecret: "s3cret",
		RedirectURL: "https://" + publicHost + "/v1/auth/callback", Roles: sharedRoles, HTTPClient: idp.Client()}, st, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewShared(st, Shared{Login: login, Roles: sharedRoles, Runs: runs})
	if err != nil {
		t.Fatal(err)
	}
	g, err := GuardShared("https://"+publicHost, h)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	return sharedAPI{idp: idp, st: st, srv: srv}
}

// req sends a request addressed to the public host with an optional
// session cookie and JSON body; it does not follow redirects.
func (f sharedAPI) req(t *testing.T, method, path, cookie, body string) *http.Response {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r, err := http.NewRequest(method, f.srv.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	r.Host = publicHost
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: cookie})
	}
	c := *f.srv.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func (f sharedAPI) json(t *testing.T, method, path, cookie, body string, want int) map[string]any {
	t.Helper()
	resp := f.req(t, method, path, cookie, body)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		t.Fatalf("%s %s: %d %s, want %d", method, path, resp.StatusCode, b, want)
	}
	var out map[string]any
	if len(b) > 0 {
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, b)
		}
	}
	return out
}

func errCode(m map[string]any) string {
	e, _ := m["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

// callback runs the browser's part of a login up to the callback and
// returns its response.
func (f sharedAPI) callback(t *testing.T, id oidcfake.Identity) *http.Response {
	t.Helper()
	f.idp.SetUser(id)
	resp := f.req(t, "GET", "/v1/auth/login", "", "")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("login: %d", resp.StatusCode)
	}
	c := *f.idp.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	ar, err := c.Get(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	ar.Body.Close()
	back, err := url.Parse(ar.Header.Get("Location"))
	if err != nil || back.Host != publicHost {
		t.Fatalf("IdP redirected to %q", ar.Header.Get("Location"))
	}
	return f.req(t, "GET", back.RequestURI(), "", "")
}

// signIn logs in and returns the session cookie value.
func (f sharedAPI) signIn(t *testing.T, sub string, groups ...string) string {
	t.Helper()
	resp := f.callback(t, oidcfake.Identity{Subject: sub, Name: sub, Groups: groups})
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/" {
		t.Fatalf("callback: %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	for _, c := range resp.Cookies() {
		if c.Name == auth.SessionCookie {
			if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || len(c.Value) != 43 {
				t.Errorf("cookie = %+v", c)
			}
			return c.Value
		}
	}
	t.Fatal("no session cookie")
	return ""
}

func TestSharedLoginMeAndLogout(t *testing.T) {
	f := setupSharedAPI(t)
	if resp := f.req(t, "GET", "/v1/me", "", ""); resp.StatusCode != 401 || resp.Header.Get(ModeHeader) != "shared" {
		t.Errorf("no session: %d, mode %q", resp.StatusCode, resp.Header.Get(ModeHeader))
	}
	ada := f.signIn(t, "ada", "steward-admins", "team-platform-leads")
	me := f.json(t, "GET", "/v1/me", ada, "", 200)
	u, _ := me["user"].(map[string]any)
	if me["mode"] != "shared" || u["name"] != "ada" || u["team_id"] != "platform" || fmt.Sprint(u["team_ids"]) != "[platform]" ||
		u["owner_id"] != identity.UserOwnerID(f.idp.URL, "ada") || len(u["roles"].([]any)) != 2 || fmt.Sprint(me["teams"]) != "[data platform]" ||
		fmt.Sprint(me["hives"]) != "[]" {
		t.Errorf("me = %v", me)
	}
	cy := f.signIn(t, "cy")
	if u := f.json(t, "GET", "/v1/me", cy, "", 200)["user"].(map[string]any); u["team_id"] != nil || len(u["roles"].([]any)) != 0 ||
		fmt.Sprint(u["team_ids"]) != "[]" {
		t.Errorf("no team: %v", u)
	}
	// Several teams (ADR-0023): team_ids lists both, team_id is null.
	eve := f.signIn(t, "eve", "team-data", "team-platform-leads")
	if u := f.json(t, "GET", "/v1/me", eve, "", 200)["user"].(map[string]any); u["team_id"] != nil ||
		fmt.Sprint(u["team_ids"]) != "[data platform]" || fmt.Sprint(u["roles"]) != "[team_admin:platform]" {
		t.Errorf("two teams: %v", u)
	}
	// The admin-token exchange does not exist in shared mode.
	f.json(t, "POST", "/v1/session", ada, `{"token":"x"}`, 404)

	if resp := f.req(t, "DELETE", "/v1/session", ada, ""); resp.StatusCode != 204 {
		t.Fatalf("logout: %d", resp.StatusCode)
	}
	f.json(t, "GET", "/v1/me", ada, "", 401)
	f.json(t, "GET", "/v1/me", cy, "", 200)
}

func TestSharedLoginRefusals(t *testing.T) {
	f := setupSharedAPI(t)
	f.signIn(t, "eve", "team-platform")
	if _, err := f.st.SetUserDisabled(ctx, identity.UserOwnerID(f.idp.URL, "eve"), true); err != nil {
		t.Fatal(err)
	}
	resp := f.callback(t, oidcfake.Identity{Subject: "eve", Groups: []string{"team-platform", "team-data"}})
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 403 || !strings.Contains(string(b), "disabled") ||
		!strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") || len(resp.Cookies()) != 0 {
		t.Errorf("disabled: %d %s", resp.StatusCode, b)
	}
	if us, _ := f.st.ListUsers(ctx); len(us) != 1 || fmt.Sprint(us[0].TeamIDs) != "[platform]" {
		t.Errorf("a refused login changed the user: %+v", us)
	}
	if resp := f.req(t, "GET", "/v1/auth/callback?code=c&state=forged", "", ""); resp.StatusCode != 400 {
		t.Errorf("forged state: %d", resp.StatusCode)
	}
	if resp := f.req(t, "GET", "/v1/auth/callback?error=access_denied", "", ""); resp.StatusCode != 400 {
		t.Errorf("IdP error: %d", resp.StatusCode)
	}
}

// Each user's M1–M3 routes act on their own data only.
func TestSharedUsersAreIsolated(t *testing.T) {
	f := setupSharedAPI(t)
	ada, bo := f.signIn(t, "ada", "team-platform"), f.signIn(t, "bo", "team-data")
	f.json(t, "POST", "/v1/entries", ada, `{"scope":"user","category":"style","key":"tone","value":{"text":"Terse."}}`, 201)
	e := f.json(t, "POST", "/v1/entries", bo, `{"scope":"user","category":"style","key":"tone","value":{"text":"Long."}}`, 201)
	if es := f.json(t, "GET", "/v1/entries", ada, "", 200)["entries"].([]any); len(es) != 1 ||
		es[0].(map[string]any)["value"].(map[string]any)["text"] != "Terse." {
		t.Errorf("ada sees %v", es)
	}
	if m := f.json(t, "GET", "/v1/entries/"+e["id"].(string), ada, "", 404); errCode(m) != "not_found" {
		t.Errorf("ada reads bo's entry: %v", m)
	}
	if m := f.json(t, "POST", "/v1/entries", ada, `{"scope":"org","category":"style","key":"x","value":{"text":"x"}}`, 400); errCode(m) != "scope_not_editable" {
		t.Errorf("org scope through /v1/entries: %v", m)
	}

	// A key issued by ada belongs to ada: her agent reads her profile.
	k := f.json(t, "POST", "/v1/agents", ada, `{"agent_id":"claude-code"}`, 201)
	v, err := resolve.NewShared(f.st, nil).Resolve(ctx, identity.Caller{AgentID: "x", AgentFromKey: true, Key: k["key"].(string)}, "task")
	if err != nil || v.OwnerID != identity.UserOwnerID(f.idp.URL, "ada") || len(v.Entries) != 1 || v.Entries[0].Value.Text != "Terse." {
		t.Fatalf("resolve with ada's key = %+v, %v", v, err)
	}
	if evs := f.json(t, "GET", "/v1/ledger", ada, "", 200)["events"].([]any); len(evs) != 1 {
		t.Errorf("ada's ledger = %v", evs)
	}
	if evs := f.json(t, "GET", "/v1/ledger", bo, "", 200)["events"].([]any); len(evs) != 0 {
		t.Errorf("bo's ledger = %v", evs)
	}
	if as := f.json(t, "GET", "/v1/agents", bo, "", 200)["agents"].([]any); len(as) != 0 {
		t.Errorf("bo's agents = %v", as)
	}
	// bo cannot revoke ada's key by id.
	kid := k["client_key"].(map[string]any)["id"].(string)
	f.json(t, "POST", "/v1/keys/"+kid+"/revoke", bo, "", 404)
}

// The permission table of spec/shared-mode.md.
func TestSharedPermissions(t *testing.T) {
	f := setupSharedAPI(t)
	admin := f.signIn(t, "ada", "steward-admins")                  // org admin, no team
	lead := f.signIn(t, "lu", "team-platform-leads")               // platform admin
	member := f.signIn(t, "cy", "team-platform")                   // platform member
	other := f.signIn(t, "bo", "team-data")                        // data member
	both := f.signIn(t, "eve", "team-data", "team-platform-leads") // data member, platform admin
	orgBody := `{"scope":"org","category":"boundary","key":"deploys","value":{"text":"No deploys on Friday."}}`
	teamBody := `{"scope":"team","category":"style","key":"tone","value":{"text":"Terse."}}`

	org := f.json(t, "POST", "/v1/org/entries", admin, orgBody, 201)
	team := f.json(t, "POST", "/v1/teams/platform/entries", lead, teamBody, 201)
	orgID, teamID := org["id"].(string), team["id"].(string)

	tests := []struct {
		who          string
		cookie       string
		method, path string
		body         string
		want         int
		code         string
	}{
		{"member reads org", member, "GET", "/v1/org/entries", "", 200, ""},
		{"member reads org entry version", member, "GET", "/v1/org/entries/" + orgID + "/versions/1", "", 200, ""},
		{"member writes org", member, "POST", "/v1/org/entries", orgBody, 403, "forbidden"},
		{"team admin writes org", lead, "PUT", "/v1/org/entries/" + orgID, `{"scope":"org","category":"boundary","key":"deploys","value":{"text":"x"},"version":1}`, 403, "forbidden"},
		{"member reads own team", member, "GET", "/v1/teams/platform/entries/" + teamID, "", 200, ""},
		{"member writes own team", member, "POST", "/v1/teams/platform/entries", teamBody, 403, "forbidden"},
		{"other team reads", other, "GET", "/v1/teams/platform/entries", "", 403, "forbidden"},
		{"member of two teams reads one", both, "GET", "/v1/teams/data/entries", "", 200, ""},
		{"member of two teams reads the other", both, "GET", "/v1/teams/platform/entries", "", 200, ""},
		{"admin of one team writes the other", both, "POST", "/v1/teams/data/entries", teamBody, 403, "forbidden"},
		{"org admin reads any team", admin, "GET", "/v1/teams/platform/entries", "", 200, ""},
		{"org admin writes a team", admin, "POST", "/v1/teams/data/entries", teamBody, 403, "forbidden"},
		{"unknown team", admin, "GET", "/v1/teams/nope/entries", "", 404, "not_found"},
		{"wrong scope for org", admin, "POST", "/v1/org/entries", teamBody, 400, "invalid"},
		{"restricted org entry", admin, "POST", "/v1/org/entries", `{"scope":"org","category":"context","key":"r","value":{"text":"x"},"sensitivity":"restricted"}`, 400, "invalid"},
		{"member lists users", member, "GET", "/v1/users", "", 403, "forbidden"},
		{"team admin lists users", lead, "GET", "/v1/users", "", 403, "forbidden"},
		{"org admin lists users", admin, "GET", "/v1/users", "", 200, ""},
		{"team admin updates team", lead, "PUT", "/v1/teams/platform/entries/" + teamID, `{"scope":"team","category":"style","key":"tone","value":{"text":"Very terse."},"version":1}`, 200, ""},
		{"stale team update", lead, "PUT", "/v1/teams/platform/entries/" + teamID, `{"scope":"team","category":"style","key":"tone","value":{"text":"x"},"version":1}`, 409, "version_conflict"},
		{"org admin deletes org", admin, "DELETE", "/v1/org/entries/" + orgID + "?version=1", "", 200, ""},
	}
	for _, tt := range tests {
		t.Run(tt.who, func(t *testing.T) {
			if m := f.json(t, tt.method, tt.path, tt.cookie, tt.body, tt.want); errCode(m) != tt.code {
				t.Errorf("code = %q, want %q", errCode(m), tt.code)
			}
		})
	}
	// The users list carries no profile, agent or ledger data.
	us := f.json(t, "GET", "/v1/users", admin, "", 200)["users"].([]any)
	if len(us) != 5 {
		t.Fatalf("users = %v", us)
	}
	for _, u := range us {
		for k := range u.(map[string]any) {
			switch k {
			case "owner_id", "name", "team_ids", "team_id", "roles", "disabled", "created_at", "last_login_at":
			default:
				t.Errorf("user field %q", k)
			}
		}
	}
}

func TestSharedDisableUser(t *testing.T) {
	f := setupSharedAPI(t)
	admin := f.signIn(t, "ada", "steward-admins")
	bo := f.signIn(t, "bo", "team-data")
	boID := identity.UserOwnerID(f.idp.URL, "bo")
	k := f.json(t, "POST", "/v1/agents", bo, `{"agent_id":"claude-code"}`, 201)["key"].(string)

	if m := f.json(t, "POST", "/v1/users/"+identity.UserOwnerID(f.idp.URL, "ada")+"/disable", admin, "", 409); errCode(m) != "conflict" {
		t.Errorf("self-disable: %v", m)
	}
	if u := f.json(t, "POST", "/v1/users/"+boID+"/disable", admin, "", 200); u["disabled"] != true {
		t.Errorf("disable = %v", u)
	}
	f.json(t, "GET", "/v1/me", bo, "", 401)
	if v, _ := resolve.NewShared(f.st, nil).Resolve(ctx, identity.Caller{AgentID: "x", AgentFromKey: true, Key: k}, "t"); v.Access.Decision != "denied" {
		t.Errorf("disabled user's agent: %s", v.Access.Decision)
	}
	if resp := f.callback(t, oidcfake.Identity{Subject: "bo", Groups: []string{"team-data"}}); resp.StatusCode != 403 {
		t.Errorf("disabled login: %d", resp.StatusCode)
	}
	f.json(t, "POST", "/v1/users/"+boID+"/enable", admin, "", 200)
	f.json(t, "GET", "/v1/me", f.signIn(t, "bo", "team-data"), "", 200)
	f.json(t, "POST", "/v1/users/user:nobody/disable", admin, "", 404)
}

func TestGuardShared(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	tests := []struct {
		public, host string
		want         int
	}{
		{"https://steward.example.org", "steward.example.org", 204},
		{"https://steward.example.org", "Steward.Example.org:443", 204},
		{"https://steward.example.org", "steward.example.org.", 204},
		{"https://steward.example.org", "steward.example.org:8443", 403},
		{"https://steward.example.org", "evil.example", 403},
		{"https://steward.example.org", "127.0.0.1", 403},
		{"http://localhost:7474", "localhost:7474", 204},
		{"http://localhost:7474", "localhost", 403},
	}
	for _, tt := range tests {
		g, err := GuardShared(tt.public, ok)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", "/v1/me", nil)
		r.Host = tt.host
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != tt.want {
			t.Errorf("%s via %s: %d, want %d", tt.host, tt.public, w.Code, tt.want)
		}
	}
	for _, bad := range []string{"", "steward.example.org", "ftp://x", "https://x/path"} {
		if _, err := GuardShared(bad, ok); err == nil {
			t.Errorf("public_url %q accepted", bad)
		}
	}
	// Cross-origin writes are refused as in local mode.
	g, _ := GuardShared("https://steward.example.org", ok)
	r := httptest.NewRequest("POST", "/v1/org/entries", nil)
	r.Host = "steward.example.org"
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Errorf("cross-site POST: %d", w.Code)
	}
}

// Local mode serves /v1/me and none of the shared-only routes.
func TestLocalMeAndNoSharedRoutes(t *testing.T) {
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "steward.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tok, err := identity.MintAdminToken()
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(st, "local", tok)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]int{"/v1/me": 200, "/v1/org/entries": 404, "/v1/teams/platform/entries": 404,
		"/v1/users": 404, "/v1/auth/login": 404} {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s: %d, want %d", path, w.Code, want)
		}
		if path == "/v1/me" && strings.TrimSpace(w.Body.String()) != `{"mode":"local"}` {
			t.Errorf("me = %s", w.Body)
		}
		if w.Header().Get(ModeHeader) != "local" {
			t.Errorf("%s: mode header %q", path, w.Header().Get(ModeHeader))
		}
	}
}

// runToken signs a run token as hiveD's Keeper does (ADR-0015).
func runToken(t *testing.T, key paseto.V4AsymmetricSecretKey, kid string, claims map[string]any) string {
	t.Helper()
	c := map[string]any{"use": "run", "hive": "acme", "colony": "research", "agent": "profile-lane",
		"agentVersion": "1.2.0", "run": "run-42", "session": "s-1", "attempt": 1, "aud": identity.RunTokenAudience}
	for k, v := range claims {
		c[k] = v
	}
	raw, _ := json.Marshal(c)
	footer, _ := json.Marshal(map[string]string{"kid": kid})
	tok, err := paseto.NewTokenFromClaimsJSON(raw, footer)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tok.SetIssuer(identity.RunTokenIssuer)
	tok.SetSubject("run-42")
	tok.SetNotBefore(now)
	tok.SetExpiration(now.Add(time.Hour))
	return tok.V4Sign(key, nil)
}

// A user binds a hiveD agent; its run tokens then read that user's
// profile, and the ledger names the Run (ADR-0015).
func TestSharedBindHived(t *testing.T) {
	key := paseto.NewV4AsymmetricSecretKey()
	runs, err := identity.NewRunTokens([]identity.TrustedHive{{Hive: "acme",
		Keys: []identity.TrustedKey{{KID: "k1", PublicKeyHex: key.Public().ExportHex()}}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := setupSharedAPIWith(t, runs)
	ada, bo := f.signIn(t, "ada", "team-platform"), f.signIn(t, "bo", "team-data")
	if hs := f.json(t, "GET", "/v1/me", ada, "", 200)["hives"].([]any); len(hs) != 1 || hs[0] != "acme" {
		t.Errorf("me.hives = %v", hs)
	}
	f.json(t, "POST", "/v1/entries", ada, `{"scope":"user","category":"style","key":"tone","value":{"text":"Terse."}}`, 201)
	svc := resolve.NewShared(f.st, runs)
	caller := identity.Caller{AgentID: "x", AgentFromKey: true, Key: runToken(t, key, "k1", nil), Client: "reported", SessionID: "reported"}
	if v, _ := svc.Resolve(ctx, caller, "task"); v.Access.Decision != "denied" || v.OwnerID != "" {
		t.Errorf("before binding: %+v", v)
	}

	bind := `{"agent_id":"mind-profile","hive":"acme","colony":"research","agent":"profile-lane"}`
	k := f.json(t, "POST", "/v1/agents/hived", ada, bind, 201)
	if k["origin"] != "hived" || k["status"] != "approved" || k["agent_id"] != "mind-profile" ||
		k["hived"].(map[string]any)["agent"] != "profile-lane" {
		t.Errorf("binding = %v", k)
	}
	if m := f.json(t, "POST", "/v1/agents/hived", ada, bind, 409); errCode(m) != "conflict" {
		t.Errorf("ada binds the same agent twice: %v", m)
	}
	if m := f.json(t, "POST", "/v1/agents/hived", ada, `{"agent_id":"a","hive":"globex","colony":"c","agent":"a"}`, 400); errCode(m) != "invalid" {
		t.Errorf("untrusted hive: %v", m)
	}
	if m := f.json(t, "POST", "/v1/agents/hived", ada, `{"agent_id":"a b","hive":"acme","colony":"c","agent":"a"}`, 400); errCode(m) != "invalid" {
		t.Errorf("bad agent id: %v", m)
	}

	v, err := svc.Resolve(ctx, caller, "task")
	if err != nil || v.Access.Decision != "delivered" || v.OwnerID != identity.UserOwnerID(f.idp.URL, "ada") ||
		v.AgentID != "mind-profile" || len(v.Entries) != 1 || v.Entries[0].Value.Text != "Terse." {
		t.Fatalf("resolve with a run token = %+v, %v", v, err)
	}
	evs := f.json(t, "GET", "/v1/ledger", ada, "", 200)["events"].([]any)
	if len(evs) != 1 {
		t.Fatalf("ada's ledger = %v", evs)
	}
	ev := evs[0].(map[string]any)
	if ev["client"] != "hived:profile-lane@1.2.0" || ev["session_id"] != "run-42" || ev["identity_verified"] != true {
		t.Errorf("event = %v", ev)
	}
	if as := f.json(t, "GET", "/v1/agents", ada, "", 200)["agents"].([]any); len(as) != 1 {
		t.Errorf("ada's agents = %v", as)
	}

	// onBehalfOf another user: refused; the bound user: delivered.
	other := caller
	other.Key = runToken(t, key, "k1", map[string]any{"onBehalfOf": "bo", "onBehalfOfIss": f.idp.URL})
	if v, _ := svc.Resolve(ctx, other, "task"); v.Access.Decision != "denied" {
		t.Errorf("onBehalfOf bo: %s", v.Access.Decision)
	}
	other.Key = runToken(t, key, "k1", map[string]any{"aud": "mindd"})
	if v, _ := svc.Resolve(ctx, other, "task"); v.Access.Decision != "denied" {
		t.Errorf("token for mindD: %s", v.Access.Decision)
	}
	other.Key = runToken(t, key, "k1", map[string]any{"onBehalfOf": "ada", "onBehalfOfIss": f.idp.URL})
	if v, _ := svc.Resolve(ctx, other, "task"); v.Access.Decision != "delivered" {
		t.Errorf("onBehalfOf ada: %s", v.Access.Decision)
	}

	// Several users per hiveD agent (ADR-0015, amended): bo binds the same
	// agent. A token naming a person reads that person's profile only; a
	// token naming no one is refused while two users have it bound.
	f.json(t, "POST", "/v1/entries", bo, `{"scope":"user","category":"style","key":"tone","value":{"text":"Chatty."}}`, 201)
	f.json(t, "POST", "/v1/agents/hived", bo, bind, 201)
	for _, c := range []struct {
		name, sub, iss        string
		decision, owner, text string
	}{
		{"ada", "ada", f.idp.URL, "delivered", identity.UserOwnerID(f.idp.URL, "ada"), "Terse."},
		{"bo", "bo", f.idp.URL, "delivered", identity.UserOwnerID(f.idp.URL, "bo"), "Chatty."},
		{"ada at another issuer", "ada", "https://elsewhere", "denied", "", ""},
		{"someone without a binding", "cy", f.idp.URL, "denied", "", ""},
		{"nobody named", "", "", "denied", "", ""},
	} {
		named := caller
		if c.sub != "" {
			named.Key = runToken(t, key, "k1", map[string]any{"onBehalfOf": c.sub, "onBehalfOfIss": c.iss})
		}
		v, _ := svc.Resolve(ctx, named, "task")
		if string(v.Access.Decision) != c.decision || v.OwnerID != c.owner || c.text != "" && (len(v.Entries) != 1 || v.Entries[0].Value.Text != c.text) {
			t.Errorf("%s: %+v", c.name, v)
		}
	}

	// Revoked: ada's Runs are denied, and with one binding left a token
	// naming no one reads bo's profile, as with a single binding before.
	f.json(t, "POST", "/v1/agents/mind-profile/revoke", ada, "", 200)
	adaTok := caller
	adaTok.Key = runToken(t, key, "k1", map[string]any{"onBehalfOf": "ada", "onBehalfOfIss": f.idp.URL})
	if v, _ := svc.Resolve(ctx, adaTok, "task"); v.Access.Decision != "denied" {
		t.Errorf("ada after revoke: %s", v.Access.Decision)
	}
	if v, _ := svc.Resolve(ctx, caller, "task"); v.Access.Decision != "delivered" || v.OwnerID != identity.UserOwnerID(f.idp.URL, "bo") {
		t.Errorf("nobody named, bo's binding left: %+v", v)
	}
	f.json(t, "POST", "/v1/agents/hived", ada, bind, 201)
	if v, _ := svc.Resolve(ctx, adaTok, "task"); v.Access.Decision != "delivered" || v.OwnerID != identity.UserOwnerID(f.idp.URL, "ada") {
		t.Errorf("ada after binding again: %+v", v)
	}
}
