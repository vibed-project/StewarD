package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibed-project/StewarD/internal/oidcfake"
	"github.com/vibed-project/StewarD/internal/resolve"
	"github.com/vibed-project/StewarD/internal/store/postgres/pgtest"
)

func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// A local-mode configuration file works like the flags.
func TestServeConfigLocal(t *testing.T) {
	dir := t.TempDir()
	addr := freePort(t)
	cfg := filepath.Join(dir, "steward.yaml")
	if err := os.WriteFile(cfg, []byte("mode: local\nlisten: "+addr+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stderr := &syncBuffer{}
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve", "--config", cfg, "--db", filepath.Join(dir, "steward.db")}, io.Discard, stderr)
	}()
	waitUp(t, "http://"+addr+"/healthz", stderr)
	cancel()
	if code := <-done; code != 0 {
		t.Errorf("exit %d: %s", code, stderr.String())
	}
}

func waitUp(t *testing.T, probe string, stderr *syncBuffer) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); ; {
		if resp, err := http.Get(probe); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve did not come up: %s", stderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Smoke test of shared mode (make test-pg): serve --config on Postgres
// with the fake IdP; sign in, issue a key, resolve over MCP.
func TestServeShared(t *testing.T) {
	dbURL := pgtest.Schema(t)
	idp := oidcfake.New("steward", "s3cret")
	defer idp.Close()
	dir := t.TempDir()
	secret := filepath.Join(dir, "oidc-secret")
	if err := os.WriteFile(secret, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STEWARD_SMOKE_DB", dbURL)
	addr := freePort(t)
	public := "http://" + addr
	cfg := filepath.Join(dir, "steward.yaml")
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf(`mode: shared
listen: %q
public_url: %s
database:
  url_env: STEWARD_SMOKE_DB
oidc:
  issuer: %s
  client_id: steward
  client_secret_file: %s
roles:
  org_admin: [steward-admins]
  teams:
    platform:
      members: [team-platform]
`, addr, public, idp.URL, secret)), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stderr := &syncBuffer{}
	done := make(chan int, 1)
	go func() { done <- run(ctx, []string{"serve", "--config", cfg}, io.Discard, stderr) }()
	waitUp(t, public+"/readyz", stderr)
	if strings.Contains(stderr.String(), "s3cret") || strings.Contains(stderr.String(), "password") {
		t.Errorf("a secret was logged: %s", stderr.String())
	}

	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(u string, cookie string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest("GET", u, nil)
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: "steward_session", Value: cookie})
		}
		resp, err := noRedirect.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	if resp := get(public+"/v1/me", ""); resp.StatusCode != 401 {
		t.Errorf("me without session: %d", resp.StatusCode)
	}

	// Sign in: StewarD → IdP → callback.
	idp.SetUser(oidcfake.Identity{Subject: "ada", Name: "Ada", Groups: []string{"steward-admins", "team-platform"}})
	toIdP := get(public+"/v1/auth/login", "").Header.Get("Location")
	back := get(toIdP, "").Header.Get("Location")
	if u, err := url.Parse(back); err != nil || "http://"+u.Host != public {
		t.Fatalf("IdP sent the browser to %q", back)
	}
	cb := get(back, "")
	var session string
	for _, c := range cb.Cookies() {
		if c.Name == "steward_session" {
			session = c.Value
		}
	}
	if cb.StatusCode != 302 || session == "" {
		t.Fatalf("callback: %d, cookies %v", cb.StatusCode, cb.Cookies())
	}

	post := func(path, body string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest("POST", public+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "steward_session", Value: session})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode != 201 {
			t.Fatalf("POST %s: %d %v", path, resp.StatusCode, out)
		}
		return out
	}
	post("/v1/org/entries", `{"scope":"org","category":"boundary","key":"deploys","value":{"text":"No deploys on Friday."}}`)
	post("/v1/entries", `{"scope":"user","category":"style","key":"tone","value":{"text":"Terse."}}`)
	key := post("/v1/agents", `{"agent_id":"claude-code"}`)["key"].(string)

	tr := &mcp.StreamableClientTransport{Endpoint: public + "/mcp",
		HTTPClient: &http.Client{Transport: headerRT{http.Header{"Authorization": {"Bearer " + key}}}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "smoke-client", Version: "1"}, nil).Connect(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "resolve", Arguments: map[string]any{"purpose": "smoke"}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res.StructuredContent)
	var v resolve.View
	json.Unmarshal(b, &v)
	if v.Access.Decision != "delivered" || v.AgentID != "claude-code" || len(v.Entries) != 2 {
		t.Errorf("view = %+v", v)
	}
	cs.Close()

	// Requests that do not address the public host are refused.
	req, _ := http.NewRequest("GET", public+"/v1/me", nil)
	req.Host = "evil.example"
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 403 {
		t.Errorf("foreign host: %v %v", resp.StatusCode, err)
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit %d: %s", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not shut down")
	}
}
