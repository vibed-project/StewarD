//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibed-project/StewarD/internal/oidcfake"
	"github.com/vibed-project/StewarD/internal/store/postgres/pgtest"
)

// sharedServer is `stewardd serve --config` in shared mode against a
// Postgres schema of its own, signing users in through a fake issuer.
type sharedServer struct {
	base string
	idp  *oidcfake.Server
	logs *bytes.Buffer
	stop func() // stops serve; also run at the end of the test
}

// sharedSetup is what outlives one run of serve: the database, the
// issuer and the files. Each start gets a new port.
type sharedSetup struct {
	db     string
	idp    *oidcfake.Server
	dir    string
	secret string
}

func newSharedSetup(t *testing.T) sharedSetup {
	t.Helper()
	dbURL := pgtest.Schema(t) // skips unless make test-e2e started Postgres
	idp := oidcfake.New("steward", "e2e-secret")
	t.Cleanup(idp.Close)
	dir := t.TempDir()
	secret := filepath.Join(dir, "oidc-secret")
	if err := os.WriteFile(secret, []byte("e2e-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return sharedSetup{db: dbURL, idp: idp, dir: dir, secret: secret}
}

func startShared(t *testing.T) sharedServer {
	t.Helper()
	return newSharedSetup(t).start(t, "")
}

// command writes a configuration with extra appended and returns serve
// for it, with its base URL.
func (u sharedSetup) command(t *testing.T, extra string) (*exec.Cmd, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	base := "http://" + addr
	cfg := filepath.Join(u.dir, "steward.yaml")
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf(`mode: shared
listen: %q
public_url: %s
database:
  url_env: STEWARD_E2E_DB
oidc:
  issuer: %s
  client_id: steward
  client_secret_file: %s
roles:
  org_admin: [steward-admins]
  teams:
    platform:
      members: [team-platform]
      admins: [team-platform-leads]
    data:
      members: [team-data]
      admins: [team-data-leads]
%s`, addr, base, u.idp.URL, u.secret, extra)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "serve", "--config", cfg)
	cmd.Env = append(os.Environ(), "STEWARD_E2E_DB="+u.db)
	return cmd, base
}

// refuse runs serve and returns what it printed; it must exit with an
// error before it is ready.
func (u sharedSetup) refuse(t *testing.T, extra string) string {
	t.Helper()
	cmd, _ := u.command(t, extra)
	done := make(chan struct{})
	timer := time.AfterFunc(20*time.Second, func() {
		select {
		case <-done:
		default:
			cmd.Process.Kill()
		}
	})
	defer timer.Stop()
	out, err := cmd.CombinedOutput()
	close(done)
	if err == nil {
		t.Errorf("serve started with:\n%s", extra)
	}
	return string(out)
}

func (u sharedSetup) start(t *testing.T, extra string) sharedServer {
	t.Helper()
	cmd, base := u.command(t, extra)
	logs := new(bytes.Buffer)
	cmd.Stderr = logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cmd.Process.Signal(syscall.SIGINT)
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve exited with %v: %s", err, logs.String())
			}
		case <-time.After(10 * time.Second):
			cmd.Process.Kill()
			t.Error("serve did not stop on SIGINT")
		}
	}
	t.Cleanup(stop)
	deadline := time.Now().Add(20 * time.Second)
	for {
		resp, err := http.Get(base + "/readyz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("shared serve not ready: %s", logs.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	return sharedServer{base: base, idp: u.idp, logs: logs, stop: stop}
}

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// signIn runs the browser's part of an OIDC login and returns the
// session cookie.
func (s sharedServer) signIn(t *testing.T, id oidcfake.Identity) string {
	t.Helper()
	s.idp.SetUser(id)
	get := func(u string) *http.Response {
		t.Helper()
		resp, err := noRedirect.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	toIdP := get(s.base + "/v1/auth/login").Header.Get("Location")
	back := get(toIdP).Header.Get("Location")
	if u, err := url.Parse(back); err != nil || "http://"+u.Host != s.base {
		t.Fatalf("the issuer sent the browser to %q", back)
	}
	for _, c := range get(back).Cookies() {
		if c.Name == "steward_session" {
			return c.Value
		}
	}
	t.Fatalf("no session after signing in as %s", id.Subject)
	return ""
}

// call sends a /v1 request with a session cookie or a bearer key
// (auth starting with "Bearer ") and decodes the JSON answer into out.
func (s sharedServer) call(t *testing.T, method, path, auth string, body, out any) int {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, s.base+path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.HasPrefix(auth, "Bearer ") {
		req.Header.Set("Authorization", auth)
	} else if auth != "" {
		req.AddCookie(&http.Cookie{Name: "steward_session", Value: auth})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	return resp.StatusCode
}

func (s sharedServer) mustCreate(t *testing.T, path, session string, e map[string]any) {
	t.Helper()
	var out map[string]any
	if code := s.call(t, "POST", path, session, e, &out); code != 201 {
		t.Fatalf("POST %s %v: %d %v", path, e, code, out)
	}
}

// remoteClient runs `stewardd mcp --remote` as a stdio subprocess, as an
// MCP host that only speaks stdio would.
func remoteClient(t *testing.T, ctx context.Context, base, key, name string) *mcp.ClientSession {
	t.Helper()
	keyFile := filepath.Join(t.TempDir(), "agent.key")
	if err := os.WriteFile(keyFile, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "mcp", "--remote", base, "--key-file", keyFile)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: name, Version: "1.0"}, nil).
		Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect %s through mcp --remote: %v", name, err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func has(v view, text string) bool {
	for _, e := range v.Entries {
		if e.Value.Text == text {
			return true
		}
	}
	return false
}

// TestM4SharedService runs the M4 done criteria against the binary in
// shared mode on Postgres: two users sign in through OIDC, each agent
// gets the org entries, its user's team entries and its user's own
// entries only; an org boundary reaches both and a user boundary cannot
// drop it; each read lands only in its user's ledger, and both ledgers
// verify; a client key opens no /v1 route.
func TestM4SharedService(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	s := startShared(t)

	// 1. Two users sign in. Ada is an org admin and leads team platform;
	// Bo leads team data.
	ada := s.signIn(t, oidcfake.Identity{Subject: "ada", Name: "Ada", Groups: []string{"steward-admins", "team-platform-leads"}})
	bo := s.signIn(t, oidcfake.Identity{Subject: "bo", Name: "Bo", Groups: []string{"team-data-leads"}})
	var me struct {
		Mode string
		User struct {
			OwnerID string `json:"owner_id"`
			TeamID  string `json:"team_id"`
			Roles   []string
		}
	}
	if s.call(t, "GET", "/v1/me", bo, nil, &me); me.Mode != "shared" || me.User.TeamID != "data" || fmt.Sprint(me.User.Roles) != "[team_admin:data]" {
		t.Fatalf("bo = %+v", me)
	}

	// Entries: org (by the org admin), one per team (by its admin), one
	// per user.
	const (
		orgRule  = "No production deploys on Fridays."
		platform = "Platform: use the paved-road templates."
		data     = "Data: never copy production data to laptops."
		adaTone  = "Ada: terse answers."
		boTone   = "Bo: explain your reasoning."
		boWeaker = "Bo: deploy whenever it suits."
	)
	s.mustCreate(t, "/v1/org/entries", ada, map[string]any{"scope": "org", "category": "boundary", "key": "deploys", "value": map[string]any{"text": orgRule}})
	s.mustCreate(t, "/v1/teams/platform/entries", ada, map[string]any{"scope": "team", "category": "boundary", "key": "templates", "value": map[string]any{"text": platform}})
	s.mustCreate(t, "/v1/teams/data/entries", bo, map[string]any{"scope": "team", "category": "boundary", "key": "data", "value": map[string]any{"text": data}})
	// An org admin reads any team but writes only teams it leads.
	if code := s.call(t, "POST", "/v1/teams/data/entries", ada, map[string]any{"scope": "team", "category": "boundary", "key": "y", "value": map[string]any{"text": "y"}}, nil); code != 403 {
		t.Errorf("ada writes team data's entries: %d", code)
	}
	s.mustCreate(t, "/v1/entries", ada, map[string]any{"scope": "user", "category": "style", "key": "tone", "value": map[string]any{"text": adaTone}})
	s.mustCreate(t, "/v1/entries", bo, map[string]any{"scope": "user", "category": "style", "key": "tone", "value": map[string]any{"text": boTone}})
	if code := s.call(t, "POST", "/v1/org/entries", bo, map[string]any{"scope": "org", "category": "boundary", "key": "x", "value": map[string]any{"text": "x"}}, nil); code != 403 {
		t.Errorf("bo writes an org entry: %d", code)
	}

	// Each user connects an agent: Ada's over HTTP, Bo's through the
	// stdio relay.
	var adaKey, boKey struct {
		Key       string `json:"key"`
		ClientKey struct {
			ID string `json:"id"`
		} `json:"client_key"`
	}
	if code := s.call(t, "POST", "/v1/agents", ada, map[string]any{"agent_id": "claude-code"}, &adaKey); code != 201 {
		t.Fatalf("ada's key: %d", code)
	}
	if code := s.call(t, "POST", "/v1/agents", bo, map[string]any{"agent_id": "cursor"}, &boKey); code != 201 {
		t.Fatalf("bo's key: %d", code)
	}
	adaAgent := httpClient(t, ctx, s.base, adaKey.Key, "claude-code")
	boAgent := remoteClient(t, ctx, s.base, boKey.Key, "cursor")

	// 2. Org, own team and own entries; never the other team's or user's.
	av := resolveVia(t, ctx, adaAgent, "ada's task")
	if av.Access.Decision != "delivered" || av.AgentID != "claude-code" || !av.IdentityVerified ||
		!has(av, orgRule) || !has(av, platform) || !has(av, adaTone) || has(av, data) || has(av, boTone) {
		t.Errorf("ada's agent got: %s (%+v)", texts(av), av.Access)
	}
	bv := resolveVia(t, ctx, boAgent, "bo's task")
	if bv.Access.Decision != "delivered" || bv.AgentID != "cursor" ||
		!has(bv, orgRule) || !has(bv, data) || !has(bv, boTone) || has(bv, platform) || has(bv, adaTone) {
		t.Errorf("bo's agent got: %s (%+v)", texts(bv), bv.Access)
	}

	// 3. A weaker scope cannot drop the org boundary: Bo's own boundary
	// with the same key is added, not substituted.
	s.mustCreate(t, "/v1/entries", bo, map[string]any{"scope": "user", "category": "boundary", "key": "deploys", "value": map[string]any{"text": boWeaker}})
	bv = resolveVia(t, ctx, boAgent, "bo's second task")
	if !has(bv, orgRule) || !has(bv, boWeaker) {
		t.Errorf("after bo's weaker boundary: %s", texts(bv))
	}
	if av = resolveVia(t, ctx, adaAgent, "ada's second task"); !has(av, orgRule) || has(av, boWeaker) {
		t.Errorf("ada after bo's boundary: %s", texts(av))
	}

	// 4. Each read lands in its own user's ledger only, and both verify.
	ledgerOf := func(session string) []event {
		t.Helper()
		var out struct{ Events []event }
		if code := s.call(t, "GET", "/v1/ledger", session, nil, &out); code != 200 {
			t.Fatalf("ledger: %d", code)
		}
		return out.Events
	}
	for name, c := range map[string]struct {
		session, agent string
		purposes       []string
	}{
		"ada": {ada, "claude-code", []string{"ada's task", "ada's second task"}},
		"bo":  {bo, "cursor", []string{"bo's task", "bo's second task"}},
	} {
		evs := ledgerOf(c.session)
		var got []string
		for _, e := range evs {
			if e.AgentID != c.agent || !e.IdentityVerified || e.Decision != "delivered" {
				t.Errorf("%s's ledger holds %+v", name, e)
			}
			got = append(got, e.Purpose)
		}
		if strings.Join(got, ",") != strings.Join(c.purposes, ",") && strings.Join(reverse(got), ",") != strings.Join(c.purposes, ",") {
			t.Errorf("%s's ledger purposes = %v, want %v", name, got, c.purposes)
		}
		var v struct {
			OK    bool `json:"ok"`
			Count int  `json:"count"`
		}
		if code := s.call(t, "GET", "/v1/ledger/verify", c.session, nil, &v); code != 200 || !v.OK || v.Count != len(c.purposes) {
			t.Errorf("%s's ledger verify: %d %+v", name, code, v)
		}
	}

	// 5. A client key opens no /v1 route: it cannot read entries, approve
	// keys or requests, issue keys or reach the other user's data.
	bearer := "Bearer " + adaKey.Key
	for _, r := range []struct{ method, path string }{
		{"GET", "/v1/me"},
		{"GET", "/v1/entries"},
		{"GET", "/v1/ledger"},
		{"GET", "/v1/org/entries"},
		{"POST", "/v1/agents"},
		{"POST", "/v1/keys/" + adaKey.ClientKey.ID + "/approve"},
		{"POST", "/v1/keys/" + boKey.ClientKey.ID + "/revoke"},
		{"GET", "/v1/users"},
	} {
		var body any
		if r.method == "POST" {
			body = map[string]any{"agent_id": "sneaky"}
		}
		if code := s.call(t, r.method, r.path, bearer, body, nil); code != 401 {
			t.Errorf("%s %s with a client key: %d", r.method, r.path, code)
		}
	}
	// Bo's session cannot touch Ada's key either.
	if code := s.call(t, "POST", "/v1/keys/"+adaKey.ClientKey.ID+"/revoke", bo, nil, nil); code != 404 {
		t.Errorf("bo revokes ada's key: %d", code)
	}
	if av = resolveVia(t, ctx, adaAgent, "ada's third task"); av.Access.Decision != "delivered" {
		t.Errorf("ada's key after the attempts: %+v", av.Access)
	}
}

func reverse(s []string) []string {
	out := make([]string, len(s))
	for i, v := range s {
		out[len(s)-1-i] = v
	}
	return out
}
