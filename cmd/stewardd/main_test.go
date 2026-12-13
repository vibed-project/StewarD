package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/resolve"
)

// syncBuffer is a goroutine-safe buffer for capturing a running command's output.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func runCmd(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(context.Background(), args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestRun(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		wantCode int
		wantOut  string
		wantErr  string
	}{
		{name: "no args prints usage", args: nil, wantCode: 2, wantErr: "Usage:"},
		{name: "version", args: []string{"version"}, wantCode: 0, wantOut: "stewardd dev"},
		{name: "help", args: []string{"--help"}, wantCode: 0, wantOut: "stewardd serve"},
		{name: "unknown command", args: []string{"nope"}, wantCode: 2, wantErr: `unknown command "nope"`},
		{name: "mcp needs agent", args: []string{"mcp"}, wantCode: 2, wantErr: "--agent is required"},
		{name: "serve refuses non-loopback", args: []string{"serve", "--addr", "0.0.0.0:7474"}, wantCode: 2, wantErr: "not a loopback address"},
		{name: "serve refuses LAN address", args: []string{"serve", "--addr", "192.168.1.5:7474"}, wantCode: 2, wantErr: "not a loopback address"},
		{name: "unknown flag", args: []string{"serve", "--bogus"}, wantCode: 2, wantErr: "flag provided but not defined"},
		{name: "stray argument", args: []string{"mcp", "--agent", "a", "extra"}, wantCode: 2, wantErr: `unexpected argument "extra"`},
		{name: "mcp bad agent", args: []string{"mcp", "--agent", "../x"}, wantCode: 2, wantErr: "--agent"},
		{name: "config with addr", args: []string{"serve", "--config", "x.yaml", "--addr", "127.0.0.1:1"}, wantCode: 2, wantErr: "set listen in the configuration file"},
		{name: "missing config", args: []string{"serve", "--config", "/nonexistent/steward.yaml"}, wantCode: 2, wantErr: "/nonexistent/steward.yaml"},
		{name: "remote with agent", args: []string{"mcp", "--remote", "https://s.example.org", "--agent", "a"}, wantCode: 2, wantErr: "drop --agent"},
		{name: "remote over http", args: []string{"mcp", "--remote", "http://s.example.org", "--key-file", "k"}, wantCode: 2, wantErr: "https URL"},
		{name: "remote needs key file", args: []string{"mcp", "--remote", "https://s.example.org"}, wantCode: 2, wantErr: "--key-file"},
		{name: "remote missing key file", args: []string{"mcp", "--remote", "https://s.example.org", "--key-file", "/nonexistent/k"}, wantCode: 1, wantErr: "/nonexistent/k"},
		{name: "ledger without verify", args: []string{"ledger"}, wantCode: 2, wantErr: "stewardd ledger verify"},
		{name: "half a head", args: []string{"ledger", "verify", "--head-seq", "3"}, wantCode: 2, wantErr: "must be given together"},
		{name: "verify missing database", args: []string{"ledger", "verify", "--db", "/nonexistent/steward.db"}, wantCode: 1, wantErr: "/nonexistent/steward.db"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, out, errOut := runCmd(t, tt.args...)
			if code != tt.wantCode {
				t.Fatalf("exit code = %d, want %d (stderr %q)", code, tt.wantCode, errOut)
			}
			if tt.wantOut != "" && !strings.Contains(out, tt.wantOut) {
				t.Errorf("stdout = %q, want substring %q", out, tt.wantOut)
			}
			if tt.wantErr != "" && !strings.Contains(errOut, tt.wantErr) {
				t.Errorf("stderr = %q, want substring %q", errOut, tt.wantErr)
			}
		})
	}
}

func TestOpenStoreCreatesPrivateFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "steward")
	path := filepath.Join(dir, "steward.db")
	st, err := openStore(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	for p, want := range map[string]os.FileMode{dir: 0o700, path: 0o600} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o", p, got, want)
		}
	}
	// Reopening an existing file works.
	st, err = openStore(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
}

func TestDefaultDBPathHonoursXDG(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "/tmp/xdg")
	if got := defaultDBPath(); got != "/tmp/xdg/steward/steward.db" {
		t.Errorf("defaultDBPath() = %q", got)
	}
}

// seed creates a database with two recorded reads and returns its path.
func seed(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "steward.db")
	st, err := openStore(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.CreateEntry(context.Background(), ownerID, profile.Entry{Scope: profile.UserScope(), Category: profile.CategoryStyle,
		Value: profile.Value{Text: "Brief."}, Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser}); err != nil {
		t.Fatal(err)
	}
	svc := resolve.New(st, ownerID)
	for _, a := range []string{"claude-code", "codex"} {
		if _, err := svc.Resolve(context.Background(), identity.Caller{AgentID: a}, "p"); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

var headHashRe = regexp.MustCompile(`head hash ([0-9a-f]{64})`)

func TestLedgerVerify(t *testing.T) {
	db := seed(t)
	code, out, _ := runCmd(t, "ledger", "verify", "--db", db)
	if code != 0 || !strings.Contains(out, "OK: 2 records verified.") {
		t.Fatalf("verify: %d %q", code, out)
	}
	m := headHashRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no head hash in %q", out)
	}

	if code, out, _ := runCmd(t, "ledger", "verify", "--db", db, "--head-seq", "2", "--head-hash", m[1]); code != 0 {
		t.Errorf("verify against own head: %d %q", code, out)
	}
	if code, out, _ := runCmd(t, "ledger", "verify", "--db", db, "--head-seq", "3", "--head-hash", m[1]); code != 1 || !strings.Contains(out, "events removed") {
		t.Errorf("verify against a later head: %d %q", code, out)
	}

	code, out, _ = runCmd(t, "ledger", "verify", "--db", db, "--json")
	var r struct {
		OK    bool `json:"ok"`
		Count int  `json:"count"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil || code != 0 || !r.OK || r.Count != 2 {
		t.Errorf("json: %d %q %v", code, out, err)
	}
}

func TestLedgerVerifyDetectsTampering(t *testing.T) {
	db := seed(t)
	st, err := openStore(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TRIGGER access_events_no_update`, `UPDATE access_events SET purpose = 'x' WHERE seq = 2`} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	code, out, _ := runCmd(t, "ledger", "verify", "--db", db)
	if code != 1 || !strings.Contains(out, "BROKEN at seq 2") {
		t.Errorf("verify tampered: %d %q", code, out)
	}
}

func TestLedgerVerifyEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "steward.db")
	st, _ := openStore(context.Background(), path)
	st.Close()
	if code, out, _ := runCmd(t, "ledger", "verify", "--db", path); code != 0 || !strings.Contains(out, "empty") {
		t.Errorf("verify empty: %d %q", code, out)
	}
}

type headerRT struct{ h http.Header }

func (rt headerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range rt.h {
		r.Header[k] = v
	}
	return http.DefaultTransport.RoundTrip(r)
}

var urlRe = regexp.MustCompile(`url=(http://127\.0\.0\.1:\d+)`)

// Smoke test: serve on a random port, use UI, REST and MCP, shut down.
func TestServe(t *testing.T) {
	db := filepath.Join(t.TempDir(), "steward.db")
	ctx, cancel := context.WithCancel(context.Background())
	stderr := &syncBuffer{}
	done := make(chan int, 1)
	go func() { done <- run(ctx, []string{"serve", "--db", db, "--addr", "127.0.0.1:0"}, io.Discard, stderr) }()

	var base string
	for deadline := time.Now().Add(10 * time.Second); base == ""; {
		if m := urlRe.FindStringSubmatch(stderr.String()); m != nil {
			base = m[1]
		} else if time.Now().After(deadline) {
			t.Fatalf("serve did not start: %s", stderr.String())
		} else {
			time.Sleep(20 * time.Millisecond)
		}
	}

	// UI
	resp, err := http.Get(base + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `<div id="root">`) {
		t.Errorf("GET /: %d", resp.StatusCode)
	}

	// REST needs the admin token serve created next to the database.
	tokB, err := os.ReadFile(filepath.Join(filepath.Dir(db), "admin.token"))
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(filepath.Join(filepath.Dir(db), "admin.token")); fi.Mode().Perm() != 0o600 {
		t.Errorf("admin.token mode = %o", fi.Mode().Perm())
	}
	token := strings.TrimSpace(string(tokB))
	admin := &http.Client{Transport: headerRT{http.Header{"Authorization": {"Bearer " + token}}}}
	if resp, err := http.Post(base+"/v1/entries", "application/json", strings.NewReader(`{}`)); err != nil || resp.StatusCode != 401 {
		t.Errorf("REST without token: %v %v", resp.StatusCode, err)
	}
	resp, err = admin.Post(base+"/v1/entries", "application/json",
		strings.NewReader(`{"scope":"user","category":"boundary","value":{"text":"Never push to main."}}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("POST /v1/entries: %d", resp.StatusCode)
	}

	// Issue a key for an HTTP client, then use MCP over streamable HTTP.
	resp, err = admin.Post(base+"/v1/agents", "application/json", strings.NewReader(`{"agent_id":"smoke"}`))
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("issue key: %v %v", resp.StatusCode, err)
	}
	var issued struct{ Key string }
	json.NewDecoder(resp.Body).Decode(&issued)
	resp.Body.Close()
	key := issued.Key
	tr := &mcp.StreamableClientTransport{Endpoint: base + "/mcp",
		HTTPClient: &http.Client{Transport: headerRT{http.Header{"Authorization": {"Bearer " + key}}}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "smoke-client", Version: "1"}, nil).Connect(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "resolve", Arguments: map[string]any{"purpose": "smoke test"}})
	if err != nil || res.IsError {
		t.Fatalf("resolve: %v %+v", err, res)
	}
	if text := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, "Never push to main.") {
		t.Errorf("resolve text = %q", text)
	}
	cs.Close()

	// REST: the read is in the ledger
	resp, err = admin.Get(base + "/v1/ledger?agent=smoke")
	if err != nil {
		t.Fatal(err)
	}
	var lg struct {
		Events []struct {
			Client  string `json:"client"`
			Purpose string `json:"purpose"`
		} `json:"events"`
	}
	json.NewDecoder(resp.Body).Decode(&lg)
	resp.Body.Close()
	if len(lg.Events) != 1 || lg.Events[0].Client != "smoke-client" || lg.Events[0].Purpose != "smoke test" {
		t.Errorf("ledger = %+v", lg.Events)
	}

	// Probes are answered whatever the Host; everything else is guarded.
	for _, path := range []string{"/healthz", "/readyz"} {
		req, _ := http.NewRequest("GET", base+path, nil)
		req.Host = "10.0.0.7:7474"
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(b) != "ok\n" {
			t.Errorf("%s: %d %q", path, resp.StatusCode, b)
		}
	}

	// Guard is applied to everything served.
	req, _ := http.NewRequest("GET", base+"/v1/entries", nil)
	req.Host = "evil.example"
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("rebinding host: %d", resp.StatusCode)
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("serve exit code = %d: %s", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not shut down")
	}
}

// The first stdio run creates a private key file and a pending key; the
// state goes to stderr, never stdout (which carries the protocol).
func TestStdioKeyFirstRunAndStates(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "steward.db")
	st, err := openStore(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	path := filepath.Join(t.TempDir(), "keys", "claude-code.key")

	var errOut bytes.Buffer
	key, err := stdioKey(ctx, st, "claude-code", path, &errOut)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", fi, err)
	}
	k, err := st.GetKeyByHash(ctx, ownerID, identity.Hash(key))
	if err != nil || k.Status != "pending" {
		t.Fatalf("registered key = %+v %v", k, err)
	}
	if out := errOut.String(); !strings.Contains(out, "was created in") || !strings.Contains(out, identity.FormatFingerprint(k.Fingerprint)) {
		t.Errorf("first run stderr = %q", out)
	}

	for _, tc := range []struct {
		prep  func()
		agent string
		want  string
	}{
		{func() {}, "claude-code", "is waiting for approval"},
		{func() { st.ApproveKey(ctx, ownerID, k.ID) }, "claude-code", "is approved"},
		{func() {}, "codex", `belongs to agent "claude-code"`},
		{func() { st.RevokeKey(ctx, ownerID, k.ID) }, "claude-code", "was revoked"},
	} {
		tc.prep()
		errOut.Reset()
		again, err := stdioKey(ctx, st, tc.agent, path, &errOut)
		if err != nil || again != key {
			t.Fatalf("rerun: %v", err)
		}
		if !strings.Contains(errOut.String(), tc.want) {
			t.Errorf("stderr = %q, want %q", errOut.String(), tc.want)
		}
	}
	if keys, _ := st.ListKeys(ctx, ownerID, ""); len(keys) != 1 {
		t.Errorf("reruns registered %d keys", len(keys))
	}
}

func TestExportAndVerifyFile(t *testing.T) {
	db := seed(t)
	out := filepath.Join(t.TempDir(), "export.json")
	code, stdout, stderr := runCmd(t, "export", "--db", db, "--out", out)
	if code != 0 || stdout != "" || !strings.Contains(stderr, "ledger records: 3)") {
		t.Fatalf("export: %d %q %q", code, stdout, stderr)
	}
	fi, err := os.Stat(out)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("export file: %v %v", fi, err)
	}
	// The export is recorded, so the database chain now has 3 records too.
	if code, out, _ := runCmd(t, "ledger", "verify", "--db", db); code != 0 || !strings.Contains(out, "OK: 3 records verified.") {
		t.Errorf("verify db after export: %d %q", code, out)
	}
	code, vout, _ := runCmd(t, "ledger", "verify", "--file", out)
	if code != 0 || !strings.Contains(vout, "OK: ledger of local, 3 records verified.") {
		t.Fatalf("verify file: %d %q", code, vout)
	}
	m := headHashRe.FindStringSubmatch(vout)
	if m == nil {
		t.Fatalf("no head hash in %q", vout)
	}
	if code, o, _ := runCmd(t, "ledger", "verify", "--file", out, "--head-seq", "4", "--head-hash", m[1]); code != 1 || !strings.Contains(o, "BROKEN") {
		t.Errorf("verify file against a later head: %d %q", code, o)
	}

	// A second export to the same file is refused before anything is recorded.
	if code, _, stderr := runCmd(t, "export", "--db", db, "--out", out); code != 1 || !strings.Contains(stderr, "exists") {
		t.Errorf("export over a file: %d %q", code, stderr)
	}
	if code, o, _ := runCmd(t, "ledger", "verify", "--db", db); code != 0 || !strings.Contains(o, "OK: 3 records verified.") {
		t.Errorf("a refused export was recorded: %q", o)
	}

	// To stdout.
	code, stdout, _ = runCmd(t, "export", "--db", db)
	if code != 0 || !strings.Contains(stdout, `"format": "steward-export/1"`) {
		t.Errorf("export to stdout: %d %.80q", code, stdout)
	}

	// Tampering is reported with exit status 1.
	b, _ := os.ReadFile(out)
	bad := filepath.Join(t.TempDir(), "bad.json")
	os.WriteFile(bad, bytes.Replace(b, []byte(`"purpose": "`), []byte(`"purpose": "x`), 1), 0o600)
	if code, o, _ := runCmd(t, "ledger", "verify", "--file", bad); code != 1 || !strings.Contains(o, "BROKEN ledger of local at seq 1") {
		t.Errorf("verify tampered file: %d %q", code, o)
	}
	os.WriteFile(bad, []byte(`{"format":"other"}`), 0o600)
	if code, _, e := runCmd(t, "ledger", "verify", "--file", bad); code != 1 || !strings.Contains(e, "not a StewarD export") {
		t.Errorf("verify a non-export: %d %q", code, e)
	}
	if code, _, e := runCmd(t, "ledger", "verify", "--file", out, "--db", db); code != 2 || !strings.Contains(e, "give one") {
		t.Errorf("--file with --db: %d %q", code, e)
	}
	if code, _, e := runCmd(t, "export", "--db", filepath.Join(t.TempDir(), "missing.db")); code != 1 || !strings.Contains(e, "database") {
		t.Errorf("export of a missing database: %d %q", code, e)
	}
}
