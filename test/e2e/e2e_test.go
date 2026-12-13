//go:build e2e

// Package e2e runs the milestone done criteria against the built stewardd
// binary, with MCP clients as real stdio subprocesses. M1: two clients
// receive their correctly merged profiles and the served API shows both
// reads with entries and versions. M2: a new client gets nothing until the
// user approves it, and revoking stops the next resolve. M3: an agent
// proposal appears as a diff and approval creates a versioned entry with
// provenance; check_outcome is recorded; comparators work through
// resolve. M4 (shared_test.go): two OIDC users on Postgres, org and team
// entries, isolated ledgers, keys that open no /v1 route. M5
// (m5_test.go): export, import, erase. M7 (m7_test.go): approval rules
// approve matching suggestions, never the rest, undo, revocation, and
// per-user rules in shared mode. Run with `make test-e2e`; the shared-mode
// tests skip without Postgres.
package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var (
	bin        string // path to the stewardd binary built in TestMain
	adminToken string // read from admin.token after serve starts
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "steward-e2e-bin")
	if err != nil {
		panic(err)
	}
	bin = filepath.Join(dir, "stewardd")
	build := exec.Command("go", "build", "-o", bin, "../../cmd/stewardd")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "building stewardd:", err)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

var urlRe = regexp.MustCompile(`url=(http://127\.0\.0\.1:\d+)`)

// startServe runs `stewardd serve` and returns its base URL and a stop func
// that interrupts it and asserts a clean exit.
func startServe(t *testing.T, db string) (string, func()) {
	t.Helper()
	cmd := exec.Command(bin, "serve", "--db", db, "--addr", "127.0.0.1:0")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	found := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stderr)
		sent := false
		for sc.Scan() {
			if m := urlRe.FindStringSubmatch(sc.Text()); m != nil && !sent {
				found <- m[1]
				sent = true
			}
		}
	}()
	var base string
	select {
	case base = <-found:
	case <-time.After(15 * time.Second):
		cmd.Process.Kill()
		t.Fatal("stewardd serve did not report its URL")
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
				t.Errorf("serve exited with %v", err)
			}
		case <-time.After(10 * time.Second):
			cmd.Process.Kill()
			t.Error("serve did not stop on SIGINT")
		}
	}
	t.Cleanup(stop)
	tok, err := os.ReadFile(filepath.Join(filepath.Dir(db), "admin.token"))
	if err != nil {
		t.Fatal(err)
	}
	adminToken = strings.TrimSpace(string(tok))
	return base, stop
}

// stdioClient launches `stewardd mcp` as a subprocess, like an MCP host does.
// XDG_CONFIG_HOME points at cfg so key files never land in the real
// user's configuration.
func stdioClient(t *testing.T, ctx context.Context, db, cfg, agent, clientName string) *mcp.ClientSession {
	t.Helper()
	cmd := exec.Command(bin, "mcp", "--db", db, "--agent", agent)
	cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+cfg)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: clientName, Version: "1.0"}, nil).
		Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect %s: %v", agent, err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

type viewEntry struct {
	ID       string                `json:"id"`
	Version  int                   `json:"version"`
	Scope    string                `json:"scope"`
	Category string                `json:"category"`
	Value    struct{ Text string } `json:"value"`
	Shadowed []string              `json:"shadowed"`
}

type view struct {
	AgentID          string `json:"agent_id"`
	IdentityVerified bool   `json:"identity_verified"`
	Access           struct {
		Decision       string `json:"decision"`
		KeyFingerprint string `json:"key_fingerprint"`
		Message        string `json:"message"`
	} `json:"access"`
	AccessEventID string      `json:"access_event_id"`
	Entries       []viewEntry `json:"entries"`
}

func resolveVia(t *testing.T, ctx context.Context, cs *mcp.ClientSession, purpose string) view {
	t.Helper()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "resolve", Arguments: map[string]any{"purpose": purpose}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("resolve error: %+v", res.Content)
	}
	b, _ := json.Marshal(res.StructuredContent)
	var v view
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func texts(v view) string {
	var s []string
	for _, e := range v.Entries {
		s = append(s, e.Value.Text)
	}
	return strings.Join(s, " | ")
}

func doJSON(t *testing.T, method, url string, body, out any) int {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+adminToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("%s %s: %v", method, url, err)
		}
	}
	return resp.StatusCode
}

type createdEntry struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}

func create(t *testing.T, base string, e map[string]any) createdEntry {
	t.Helper()
	var out createdEntry
	if code := doJSON(t, "POST", base+"/v1/entries", e, &out); code != 201 {
		t.Fatalf("create %v: %d", e, code)
	}
	return out
}

type event struct {
	Seq              int    `json:"seq"`
	AgentID          string `json:"agent_id"`
	Client           string `json:"client"`
	SessionID        string `json:"session_id"`
	Purpose          string `json:"purpose"`
	IdentityVerified bool   `json:"identity_verified"`
	Decision         string `json:"decision"`
	Entries          []struct {
		ID      string `json:"id"`
		Version int    `json:"version"`
	} `json:"entries"`
}

func ledgerEvents(t *testing.T, base string) []event {
	t.Helper()
	var out struct{ Events []event }
	if code := doJSON(t, "GET", base+"/v1/ledger", nil, &out); code != 200 {
		t.Fatalf("ledger: %d", code)
	}
	return out.Events
}

func refsOf(e event) string {
	var s []string
	for _, r := range e.Entries {
		s = append(s, fmt.Sprintf("%s@%d", r.ID, r.Version))
	}
	return strings.Join(s, ",")
}

func refsOfView(v view) string {
	var s []string
	for _, e := range v.Entries {
		s = append(s, fmt.Sprintf("%s@%d", e.ID, e.Version))
	}
	return strings.Join(s, ",")
}

type agentInfo struct {
	AgentID string `json:"agent_id"`
	Status  string `json:"status"`
	Reads   int    `json:"reads"`
	Keys    []struct {
		ID          string `json:"id"`
		Status      string `json:"status"`
		Fingerprint string `json:"fingerprint"`
	} `json:"keys"`
	ActiveGrant *struct {
		ID string `json:"id"`
	} `json:"active_grant"`
}

func agentsOf(t *testing.T, base string) []agentInfo {
	t.Helper()
	var out struct{ Agents []agentInfo }
	if code := doJSON(t, "GET", base+"/v1/agents", nil, &out); code != 200 {
		t.Fatalf("agents: %d", code)
	}
	return out.Agents
}

// approvePending approves every pending key through the REST API the UI
// uses, after checking it shows the fingerprint the client reported.
func approvePending(t *testing.T, base string, fingerprints map[string]string) {
	t.Helper()
	for _, a := range agentsOf(t, base) {
		for _, k := range a.Keys {
			if k.Status != "pending" {
				continue
			}
			if fingerprints[a.AgentID] != k.Fingerprint {
				t.Errorf("%s: UI fingerprint %s, client reported %s", a.AgentID, k.Fingerprint, fingerprints[a.AgentID])
			}
			if code := doJSON(t, "POST", base+"/v1/keys/"+k.ID+"/approve", nil, nil); code != 200 {
				t.Fatalf("approve %s: %d", a.AgentID, code)
			}
		}
	}
}

func revokeGrant(t *testing.T, base, agent string) {
	t.Helper()
	for _, a := range agentsOf(t, base) {
		if a.AgentID == agent && a.ActiveGrant != nil {
			if code := doJSON(t, "POST", base+"/v1/grants/"+a.ActiveGrant.ID+"/revoke", nil, nil); code != 200 {
				t.Fatalf("revoke grant: %d", code)
			}
			return
		}
	}
	t.Fatalf("%s has no active grant", agent)
}

// TestDoneCriteria covers M1 ("two different MCP clients receive their
// correctly merged profile, and the UI shows both reads with entries and
// versions") and M2 ("a new agent gets nothing until the user approves it,
// and revoking stops the next resolve").
func TestDoneCriteria(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	db := filepath.Join(t.TempDir(), "steward.db")
	cfg := t.TempDir()
	base, stopServe := startServe(t, db)

	// The user writes their profile through the API the UI uses.
	push := create(t, base, map[string]any{"scope": "user", "category": "boundary", "key": "git.push_main",
		"value": map[string]any{"text": "Never push to main."}})
	style := create(t, base, map[string]any{"scope": "user", "category": "style", "key": "length",
		"value": map[string]any{"text": "Short answers."}})
	codexStyle := create(t, base, map[string]any{"scope": "agent:codex", "category": "style", "key": "length",
		"value": map[string]any{"text": "Detailed reviews."}})
	create(t, base, map[string]any{"scope": "agent:codex", "category": "boundary", "key": "git.push_main",
		"value": map[string]any{"text": "Never force-push."}})
	create(t, base, map[string]any{"scope": "agent:claude-code", "category": "preference",
		"value": map[string]any{"text": "Prefers Go."}})
	create(t, base, map[string]any{"scope": "user", "category": "context", "key": "employer", "sensitivity": "restricted",
		"value": map[string]any{"text": "SECRET employer"}})

	// Two different MCP clients, each a separate stdio process, as hosts launch them.
	claude := stdioClient(t, ctx, db, cfg, "claude-code", "Claude Code")
	codex := stdioClient(t, ctx, db, cfg, "codex", "codex-cli")

	// M2: new clients get nothing until the user approves them.
	fingerprints := map[string]string{}
	for _, cs := range []*mcp.ClientSession{claude, codex} {
		v := resolveVia(t, ctx, cs, "first contact")
		if v.Access.Decision != "pending" || len(v.Entries) != 0 || v.IdentityVerified || v.Access.KeyFingerprint == "" {
			t.Fatalf("new client view = %+v", v)
		}
		fingerprints[v.AgentID] = v.Access.KeyFingerprint
	}
	// An agent on this machine cannot approve itself without the admin token.
	for _, a := range agentsOf(t, base) {
		req, _ := http.NewRequest("POST", base+"/v1/keys/"+a.Keys[0].ID+"/approve", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("self-approval without the admin token: %d", resp.StatusCode)
		}
	}
	if v := resolveVia(t, ctx, claude, "still pending"); v.Access.Decision != "pending" {
		t.Fatalf("after failed self-approval: %s", v.Access.Decision)
	}
	for _, agent := range []string{"claude-code", "codex"} {
		if fi, err := os.Stat(filepath.Join(cfg, "steward", "keys", agent+".key")); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("key file for %s: %v %v", agent, fi, err)
		}
	}
	approvePending(t, base, fingerprints)

	cv := resolveVia(t, ctx, claude, "write release notes")
	xv := resolveVia(t, ctx, codex, "review PR 42")

	if got, want := texts(cv), "Never push to main. | Short answers. | Prefers Go."; got != want {
		t.Errorf("claude-code view:\n got %s\nwant %s", got, want)
	}
	// Codex: user boundary kept alongside its own same-key boundary;
	// its style overrides the user's and lists it as shadowed.
	if got, want := texts(xv), "Never push to main. | Never force-push. | Detailed reviews."; got != want {
		t.Errorf("codex view:\n got %s\nwant %s", got, want)
	}
	for _, e := range xv.Entries {
		if e.ID == codexStyle.ID && (len(e.Shadowed) != 1 || e.Shadowed[0] != style.ID) {
			t.Errorf("codex style shadowed = %v, want [%s]", e.Shadowed, style.ID)
		}
	}
	for _, v := range []view{cv, xv} {
		if strings.Contains(texts(v), "SECRET") {
			t.Errorf("%s received a restricted entry", v.AgentID)
		}
		if !v.IdentityVerified || v.Access.Decision != "delivered" {
			t.Errorf("%s after approval: verified %v, decision %s", v.AgentID, v.IdentityVerified, v.Access.Decision)
		}
	}

	// The resource is a recorded read too.
	rr, err := codex.ReadResource(ctx, &mcp.ReadResourceParams{URI: "steward://profile/resolved"})
	if err != nil {
		t.Fatal(err)
	}
	var rv view
	if err := json.Unmarshal([]byte(rr.Contents[0].Text), &rv); err != nil || texts(rv) != texts(xv) {
		t.Errorf("resource view = %s (%v)", texts(rv), err)
	}

	// The served API (what the UI shows) has every read with entries and versions.
	evs := ledgerEvents(t, base)
	if len(evs) != 6 {
		t.Fatalf("ledger has %d events, want 6", len(evs))
	}
	for _, e := range evs[:3] {
		if e.Decision != "pending" || len(e.Entries) != 0 || e.IdentityVerified {
			t.Errorf("first-contact event = %+v", e)
		}
	}
	evs = evs[3:]
	checks := []struct {
		agent, client, purpose string
		v                      view
	}{
		{"claude-code", "Claude Code", "write release notes", cv},
		{"codex", "codex-cli", "review PR 42", xv},
		{"codex", "codex-cli", "resource:read", rv},
	}
	for i, c := range checks {
		e := evs[i]
		if e.AgentID != c.agent || e.Client != c.client || e.Purpose != c.purpose || !e.IdentityVerified || e.Decision != "delivered" {
			t.Errorf("event %d = %+v", i+1, e)
		}
		if refsOf(e) != refsOfView(c.v) {
			t.Errorf("event %d entries %s, view delivered %s", i+1, refsOf(e), refsOfView(c.v))
		}
	}
	if evs[0].SessionID == evs[1].SessionID || evs[1].SessionID != evs[2].SessionID {
		t.Errorf("session ids: %q %q %q (want two processes, codex's reads in one session)", evs[0].SessionID, evs[1].SessionID, evs[2].SessionID)
	}

	if as := agentsOf(t, base); len(as) != 2 || as[0].Status != "approved" || as[1].Status != "approved" {
		t.Errorf("agents = %+v", as)
	}

	// An edit is visible to the next read and recorded as a new version.
	upd := map[string]any{"scope": "user", "category": "boundary", "key": "git.push_main",
		"value": map[string]any{"text": "Never push to main or release/*."}, "version": push.Version}
	if code := doJSON(t, "PUT", base+"/v1/entries/"+push.ID, upd, nil); code != 200 {
		t.Fatalf("update: %d", code)
	}
	cv2 := resolveVia(t, ctx, claude, "second task")
	if !strings.Contains(texts(cv2), "release/*") {
		t.Errorf("edit not visible: %s", texts(cv2))
	}
	evs = ledgerEvents(t, base)[3:]
	if refsOf(evs[0]) == refsOf(evs[3]) || !strings.Contains(refsOf(evs[3]), push.ID+"@2") || !strings.Contains(refsOf(evs[0]), push.ID+"@1") {
		t.Errorf("versions not recorded: first %s, last %s", refsOf(evs[0]), refsOf(evs[3]))
	}
	// The content each read delivered is still retrievable by version.
	var old struct {
		Value struct{ Text string } `json:"value"`
	}
	doJSON(t, "GET", fmt.Sprintf("%s/v1/entries/%s/versions/1", base, push.ID), nil, &old)
	if old.Value.Text != "Never push to main." {
		t.Errorf("version 1 text = %q", old.Value.Text)
	}

	// M2: revoking stops the next resolve, in the running client process.
	revokeGrant(t, base, "codex")
	if v := resolveVia(t, ctx, codex, "after revoke"); v.Access.Decision != "denied" || len(v.Entries) != 0 {
		t.Errorf("after revoke = %+v", v)
	}
	if v := resolveVia(t, ctx, claude, "unaffected"); v.Access.Decision != "delivered" {
		t.Errorf("claude-code after codex revoke = %s", v.Access.Decision)
	}

	// The chain verifies from the CLI too, while serve is still running.
	out, err := exec.Command(bin, "ledger", "verify", "--db", db).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "OK: 9 records verified.") {
		t.Errorf("ledger verify: %v\n%s", err, out)
	}

	claude.Close()
	codex.Close()
	stopServe()
}

type bearerRT struct{ key string }

func (b bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b.key != "" {
		r.Header.Set("Authorization", "Bearer "+b.key)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func httpClient(t *testing.T, ctx context.Context, base, key, name string) *mcp.ClientSession {
	t.Helper()
	tr := &mcp.StreamableClientTransport{Endpoint: base + "/mcp", HTTPClient: &http.Client{Transport: bearerRT{key}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: name, Version: "1"}, nil).Connect(ctx, tr, nil)
	if err != nil {
		t.Fatalf("connect %s over HTTP: %v", name, err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// TestM2Consent covers the rest of the M2 surface against the binary: an
// HTTP client with an issued key, request_access and its approval, a key
// revoke in a running client, and the CLI refusing to approve without a
// terminal.
func TestM2Consent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	db := filepath.Join(t.TempDir(), "steward.db")
	cfg := t.TempDir()
	base, stopServe := startServe(t, db)
	create(t, base, map[string]any{"scope": "user", "category": "boundary", "value": map[string]any{"text": "Never email on my behalf."}})
	create(t, base, map[string]any{"scope": "user", "category": "style", "value": map[string]any{"text": "Brief."}})
	create(t, base, map[string]any{"scope": "user", "category": "context", "value": map[string]any{"text": "Berlin."}})

	// HTTP: no key gets nothing; an issued key is approved with the default grant.
	anon := httpClient(t, ctx, base, "", "anon")
	if v := resolveVia(t, ctx, anon, "who am i"); v.Access.Decision != "denied" || len(v.Entries) != 0 {
		t.Errorf("keyless HTTP = %+v", v)
	}
	var issued struct {
		Key       string `json:"key"`
		ClientKey struct {
			ID string `json:"id"`
		} `json:"client_key"`
	}
	if code := doJSON(t, "POST", base+"/v1/agents", map[string]any{"agent_id": "cursor"}, &issued); code != 201 {
		t.Fatalf("issue key: %d", code)
	}
	cursor := httpClient(t, ctx, base, issued.Key, "Cursor")
	if v := resolveVia(t, ctx, cursor, "edit a file"); v.Access.Decision != "delivered" || v.AgentID != "cursor" || texts(v) != "Never email on my behalf. | Brief. | Berlin." {
		t.Errorf("cursor = %+v (%s)", v, texts(v))
	}

	// stdio: a new client asks for style; approving the request approves its key too.
	gemini := stdioClient(t, ctx, db, cfg, "gemini", "gemini-cli")
	res, err := gemini.CallTool(ctx, &mcp.CallToolParams{Name: "request_access",
		Arguments: map[string]any{"categories": []string{"style"}, "reason": "to match your tone"}})
	if err != nil || res.IsError {
		t.Fatalf("request_access: %v %+v", err, res)
	}
	if v := resolveVia(t, ctx, gemini, "before approval"); v.Access.Decision != "pending" {
		t.Fatalf("gemini before approval = %s", v.Access.Decision)
	}

	// The CLI refuses to approve without a terminal, even with the right fingerprint.
	var fp string
	for _, a := range agentsOf(t, base) {
		if a.AgentID == "gemini" {
			fp = a.Keys[0].Fingerprint
		}
	}
	cli := exec.Command(bin, "agents", "approve", "gemini", "--db", db)
	cli.Stdin = strings.NewReader(fp + "\n")
	if out, err := cli.CombinedOutput(); err == nil || !strings.Contains(string(out), "needs you at a terminal") {
		t.Errorf("CLI approve without a terminal: %v %s", err, out)
	}

	var reqs struct {
		Requests []struct {
			ID string `json:"id"`
		}
	}
	doJSON(t, "GET", base+"/v1/requests?status=open", nil, &reqs)
	if len(reqs.Requests) != 1 {
		t.Fatalf("open requests = %+v", reqs.Requests)
	}
	if code := doJSON(t, "POST", base+"/v1/requests/"+reqs.Requests[0].ID+"/approve", nil, nil); code != 200 {
		t.Fatalf("approve request: %d", code)
	}
	if v := resolveVia(t, ctx, gemini, "after approval"); v.Access.Decision != "delivered" || texts(v) != "Never email on my behalf. | Brief." {
		t.Errorf("gemini after approval = %s (%s)", v.Access.Decision, texts(v))
	}

	// Revoking a key stops the next resolve of the running HTTP client.
	if code := doJSON(t, "POST", base+"/v1/keys/"+issued.ClientKey.ID+"/revoke", nil, nil); code != 200 {
		t.Fatalf("revoke key: %d", code)
	}
	if v := resolveVia(t, ctx, cursor, "after revoke"); v.Access.Decision != "denied" || len(v.Entries) != 0 || v.IdentityVerified {
		t.Errorf("cursor after revoke = %+v", v)
	}

	var decisions []string
	for _, e := range ledgerEvents(t, base) {
		decisions = append(decisions, e.AgentID+":"+e.Decision)
	}
	if got := strings.Join(decisions, " "); got != "unknown:denied cursor:delivered gemini:pending gemini:delivered cursor:denied" {
		t.Errorf("ledger = %s", got)
	}
	out, err := exec.Command(bin, "ledger", "verify", "--db", db).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "OK: 5 records verified.") {
		t.Errorf("ledger verify: %v\n%s", err, out)
	}
	// Close the long-lived HTTP sessions first so serve shuts down at once.
	anon.Close()
	cursor.Close()
	gemini.Close()
	stopServe()
}

// TestM3ProposalsAndContracts covers the M3 done criterion against the
// binary with a real stdio client: "an agent proposal appears as a diff,
// and approval creates a versioned entry with provenance", plus typed
// entries, check_outcome in the ledger and boundary comparators through
// resolve.
func TestM3ProposalsAndContracts(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	db := filepath.Join(t.TempDir(), "steward.db")
	cfg := t.TempDir()
	base, stopServe := startServe(t, db)

	tone := create(t, base, map[string]any{"scope": "user", "category": "style", "key": "tone", "value": map[string]any{"text": "Short answers."}})
	dod := create(t, base, map[string]any{"scope": "user", "category": "expectation", "key": "dod",
		"schema": map[string]any{"template": "checklist"},
		"value": map[string]any{"text": "Tests pass and docs are updated.",
			"data": map[string]any{"items": []any{map[string]any{"id": "tests", "text": "Tests pass"}, map[string]any{"id": "docs", "text": "Docs updated"}}}}})
	strict := create(t, base, map[string]any{"scope": "user", "category": "boundary", "key": "git",
		"schema": map[string]any{"template": "forbidden_actions"},
		"value":  map[string]any{"text": "Never push to main or release branches.", "data": map[string]any{"actions": []string{"git.push:main", "git.push:release/*"}}}})
	loose := create(t, base, map[string]any{"scope": "agent:claude-code", "category": "boundary", "key": "git",
		"schema": map[string]any{"template": "forbidden_actions"},
		"value":  map[string]any{"text": "Never push to main.", "data": map[string]any{"actions": []string{"git.push:main"}}}})

	// A real stdio client, approved through the API.
	claude := stdioClient(t, ctx, db, cfg, "claude-code", "Claude Code")
	v := resolveVia(t, ctx, claude, "first contact")
	approvePending(t, base, map[string]string{"claude-code": v.Access.KeyFingerprint})

	// Comparators through resolve: the stricter user boundary wins over the
	// looser agent-scope one, which is listed as tightened.
	res, err := claude.CallTool(ctx, &mcp.CallToolParams{Name: "resolve", Arguments: map[string]any{"purpose": "fix a bug"}})
	if err != nil || res.IsError {
		t.Fatalf("resolve: %v %+v", err, res)
	}
	var tv struct {
		Entries []struct {
			ID        string          `json:"id"`
			Version   int             `json:"version"`
			Category  string          `json:"category"`
			Schema    json.RawMessage `json:"schema"`
			Tightened []string        `json:"tightened"`
			Value     struct {
				Text string `json:"text"`
			} `json:"value"`
		} `json:"entries"`
	}
	b, _ := json.Marshal(res.StructuredContent)
	json.Unmarshal(b, &tv)
	var boundaries []string
	for _, e := range tv.Entries {
		if e.Category == "boundary" {
			boundaries = append(boundaries, e.ID)
			if e.ID == strict.ID && (len(e.Tightened) != 1 || e.Tightened[0] != loose.ID || string(e.Schema) != `{"template":"forbidden_actions"}`) {
				t.Errorf("strict boundary = %+v", e)
			}
		}
	}
	if strings.Join(boundaries, ",") != strict.ID {
		t.Errorf("delivered boundaries = %v, want only the strict one", boundaries)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{"(id " + dod.ID + ", version 1)", "form: template checklist", "checkable with check_outcome", "call propose_update"} {
		if !strings.Contains(text, want) {
			t.Errorf("resolve text missing %q:\n%s", want, text)
		}
	}

	// The agent proposes a change; it appears as a diff over REST.
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		res, err := claude.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", name, err, res)
		}
		out, _ := res.StructuredContent.(map[string]any)
		return out
	}
	prop := call("propose_update", map[string]any{"kind": "update", "target_entry_id": tone.ID, "target_version": 1,
		"reason": "You asked for shorter answers twice.",
		"entry":  map[string]any{"scope": "user", "category": "style", "key": "tone", "value": map[string]any{"text": "Very short answers."}, "sensitivity": "normal"}})
	pid, _ := prop["proposal_id"].(string)
	if pid == "" || prop["status"] != "pending" {
		t.Fatalf("propose = %v", prop)
	}
	type entryOut struct {
		ID      string `json:"id"`
		Version int    `json:"version"`
		Source  string `json:"source"`
		Value   struct {
			Text string `json:"text"`
		} `json:"value"`
	}
	var detail struct {
		Proposal struct {
			Status string `json:"status"`
			Draft  struct {
				Value struct {
					Text string `json:"text"`
				} `json:"value"`
			} `json:"draft"`
		} `json:"proposal"`
		Base    *entryOut `json:"base"`
		Current *entryOut `json:"current"`
	}
	if code := doJSON(t, "GET", base+"/v1/proposals/"+pid, nil, &detail); code != 200 || detail.Base == nil || detail.Current == nil ||
		detail.Base.Value.Text != "Short answers." || detail.Proposal.Draft.Value.Text != "Very short answers." {
		t.Fatalf("detail: %d %+v", code, detail)
	}
	// Nothing changed yet.
	if v := resolveVia(t, ctx, claude, "before approval"); !strings.Contains(texts(v), "Short answers.") || strings.Contains(texts(v), "Very short") {
		t.Errorf("before approval: %s", texts(v))
	}

	// The user edits the entry meanwhile: approving is stale, then the user
	// approves an edited version onto the current one.
	doJSON(t, "PUT", base+"/v1/entries/"+tone.ID, map[string]any{"scope": "user", "category": "style", "key": "tone",
		"value": map[string]any{"text": "Short answers in English."}, "version": 1}, nil)
	var eb struct {
		Error struct{ Code string } `json:"error"`
	}
	if code := doJSON(t, "POST", base+"/v1/proposals/"+pid+"/approve", nil, &eb); code != 409 || eb.Error.Code != "stale" {
		t.Fatalf("stale approve: %d %+v", code, eb)
	}
	var approved struct {
		Entry entryOut `json:"entry"`
	}
	edit := map[string]any{"scope": "user", "category": "style", "key": "tone", "value": map[string]any{"text": "Very short answers in English."}}
	if code := doJSON(t, "POST", base+"/v1/proposals/"+pid+"/approve", map[string]any{"draft": edit, "rebase": true}, &approved); code != 200 {
		t.Fatalf("approve: %d", code)
	}
	if e := approved.Entry; e.ID != tone.ID || e.Version != 3 || e.Source != "agent_proposal:claude-code" || e.Value.Text != "Very short answers in English." {
		t.Errorf("approved entry = %+v", e)
	}
	var history entryOut
	doJSON(t, "GET", base+"/v1/entries/"+tone.ID+"/versions/2", nil, &history)
	if history.Source != "user" || history.Value.Text != "Short answers in English." {
		t.Errorf("version 2 = %+v", history)
	}
	if v := resolveVia(t, ctx, claude, "after approval"); !strings.Contains(texts(v), "Very short answers in English.") {
		t.Errorf("after approval: %s", texts(v))
	}

	// check_outcome: fail, pass, and not_checkable for free text.
	fail := call("check_outcome", map[string]any{"expectation_id": dod.ID, "result": map[string]any{"done": []string{"tests"}}})
	if fail["outcome"] != "fail" || fail["error_count"] != float64(1) {
		t.Errorf("fail check = %v", fail)
	}
	pass := call("check_outcome", map[string]any{"expectation_id": dod.ID, "result": map[string]any{"done": []string{"tests", "docs"}}})
	if pass["outcome"] != "pass" {
		t.Errorf("pass check = %v", pass)
	}
	if nc := call("check_outcome", map[string]any{"expectation_id": tone.ID, "result": map[string]any{}}); nc["outcome"] != "not_checkable" {
		t.Errorf("free text check = %v", nc)
	}

	var checks struct {
		Events []struct {
			Kind       string `json:"kind"`
			Outcome    string `json:"outcome"`
			ErrorCount int    `json:"error_count"`
			Client     string `json:"client"`
			Entries    []struct {
				ID      string `json:"id"`
				Version int    `json:"version"`
			} `json:"entries"`
		}
	}
	doJSON(t, "GET", base+"/v1/ledger?kind=check", nil, &checks)
	if len(checks.Events) != 2 || checks.Events[0].Outcome != "fail" || checks.Events[0].ErrorCount != 1 ||
		checks.Events[1].Outcome != "pass" || checks.Events[1].Client != "Claude Code" || checks.Events[1].Entries[0].ID != dod.ID {
		t.Errorf("check records = %+v", checks.Events)
	}
	var kinds []string
	for _, e := range ledgerEvents(t, base) {
		kinds = append(kinds, e.Decision)
	}
	// pending, three delivered reads, then two checks (no decision).
	if got := strings.Join(kinds, ","); got != "pending,delivered,delivered,delivered,," {
		t.Errorf("ledger decisions = %q", got)
	}
	out, err := exec.Command(bin, "ledger", "verify", "--db", db).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "OK: 6 records verified.") {
		t.Errorf("ledger verify: %v\n%s", err, out)
	}
	claude.Close()
	stopServe()
}
