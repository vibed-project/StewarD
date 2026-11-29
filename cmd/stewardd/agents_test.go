package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/resolve"
	"github.com/vibed-project/StewarD/internal/store"
)

// withTerminal makes the CLI see a terminal (or not) that answers input.
func withTerminal(t *testing.T, tty bool, input string) {
	t.Helper()
	oldIn, oldTTY := stdin, stdinIsTerminal
	stdin, stdinIsTerminal = strings.NewReader(input), func() bool { return tty }
	t.Cleanup(func() { stdin, stdinIsTerminal = oldIn, oldTTY })
}

// pendingDB returns a database with a pending stdio key for claude-code.
func pendingDB(t *testing.T) (string, store.ClientKey, string) {
	t.Helper()
	db := filepath.Join(t.TempDir(), "steward.db")
	st, err := openStore(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	key, _ := identity.MintKey()
	k, _, err := identity.RegisterStdioKey(context.Background(), st, ownerID, "claude-code", key, "Claude Code")
	if err != nil {
		t.Fatal(err)
	}
	return db, k, key
}

func decision(t *testing.T, db, agent, key string) string {
	t.Helper()
	st, err := openStore(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	v, err := resolve.New(st, ownerID).Resolve(context.Background(), identity.Caller{AgentID: agent, Key: key}, "p")
	if err != nil {
		t.Fatal(err)
	}
	return string(v.Access.Decision)
}

func TestAgentsApproveNeedsTerminalAndFingerprint(t *testing.T) {
	db, k, key := pendingDB(t)

	// An agent's shell tool has no terminal: refused, nothing approved.
	withTerminal(t, false, identity.FormatFingerprint(k.Fingerprint)+"\n")
	code, out0, errOut := runCmd(t, "agents", "approve", "claude-code", "--db", db)
	if code != exitFailure || !strings.Contains(errOut, "needs you at a terminal") || out0 != "" {
		t.Fatalf("no tty: %d %q", code, errOut)
	}
	// The pending fingerprint is never printed; the user must type it.
	withTerminal(t, true, "0000-0000-0000-0000\n")
	code, out, errOut := runCmd(t, "agents", "approve", "claude-code", "--db", db)
	if code != exitFailure || !strings.Contains(errOut, "nothing was approved") || strings.Contains(out, k.Fingerprint[:4]) {
		t.Fatalf("wrong fingerprint: %d %q %q", code, out, errOut)
	}
	if d := decision(t, db, "claude-code", key); d != "pending" {
		t.Fatalf("after refusals = %s", d)
	}

	withTerminal(t, true, strings.ToUpper(identity.FormatFingerprint(k.Fingerprint))+"\n")
	code, out, errOut = runCmd(t, "agents", "approve", "claude-code", "--db", db)
	if code != exitOK || !strings.Contains(out, "Approved key") {
		t.Fatalf("approve: %d %q %q", code, out, errOut)
	}
	if d := decision(t, db, "claude-code", key); d != "delivered" {
		t.Errorf("after approve = %s", d)
	}

	withTerminal(t, true, "x\n")
	if code, _, errOut := runCmd(t, "agents", "approve", "claude-code", "--db", db); code != exitFailure || !strings.Contains(errOut, "no key waiting") {
		t.Errorf("approve again: %d %q", code, errOut)
	}
	if code, _, errOut := runCmd(t, "agents", "approve", "ghost", "--db", db); code != exitFailure || !strings.Contains(errOut, `no agent "ghost"`) {
		t.Errorf("approve ghost: %d %q", code, errOut)
	}
}

var keyRe = regexp.MustCompile(`stwd_[a-z2-7]{52}`)

func TestAgentsAdd(t *testing.T) {
	db, _, _ := pendingDB(t)
	withTerminal(t, false, "cursor\n")
	if code, _, _ := runCmd(t, "agents", "add", "cursor", "--db", db); code != exitFailure {
		t.Fatalf("add without tty: %d", code)
	}
	withTerminal(t, true, "curser\n")
	if code, _, errOut := runCmd(t, "agents", "add", "cursor", "--db", db); code != exitFailure || !strings.Contains(errOut, "did not match") {
		t.Fatalf("add mismatch: %d %q", code, errOut)
	}
	withTerminal(t, true, "cursor\n")
	code, out, errOut := runCmd(t, "agents", "add", "cursor", "--db", db)
	key := keyRe.FindString(out)
	if code != exitOK || key == "" {
		t.Fatalf("add: %d %q %q", code, out, errOut)
	}
	st, _ := openStore(context.Background(), db)
	v, err := resolve.New(st, ownerID).Resolve(context.Background(), identity.Caller{AgentID: "label", AgentFromKey: true, Key: key}, "p")
	st.Close()
	if err != nil || v.Access.Decision != "delivered" || v.AgentID != "cursor" {
		t.Errorf("issued key: %+v %v", v.Access, err)
	}
}

func TestAgentsListAndRevoke(t *testing.T) {
	db, k, key := pendingDB(t)
	code, out, _ := runCmd(t, "agents", "list", "--db", db)
	if code != exitOK || !strings.Contains(out, "claude-code") || !strings.Contains(out, "pending") || !strings.Contains(out, "AGENT") {
		t.Fatalf("list: %d %q", code, out)
	}
	code, out, _ = runCmd(t, "agents", "list", "--db", db, "--json")
	var js struct {
		Agents []struct {
			AgentID string `json:"agent_id"`
			Status  string `json:"status"`
		}
	}
	if code != exitOK || json.Unmarshal([]byte(out), &js) != nil || len(js.Agents) != 1 || js.Agents[0].Status != "pending" {
		t.Fatalf("list json: %d %q", code, out)
	}

	// Revoking needs no terminal: it only takes access away.
	withTerminal(t, false, "")
	if code, _, errOut := runCmd(t, "agents", "revoke", "claude-code", "--key", "0000000000000000", "--db", db); code != exitFailure || !strings.Contains(errOut, "no key with fingerprint") {
		t.Errorf("revoke unknown key: %d %q", code, errOut)
	}
	code, out, _ = runCmd(t, "agents", "revoke", "claude-code", "--key", identity.FormatFingerprint(k.Fingerprint), "--db", db)
	if code != exitOK || !strings.Contains(out, "Revoked key") {
		t.Fatalf("revoke key: %d %q", code, out)
	}
	if d := decision(t, db, "claude-code", key); d != "denied" {
		t.Errorf("after key revoke = %s", d)
	}
	if code, out, _ := runCmd(t, "agents", "revoke", "claude-code", "--db", db); code != exitOK || !strings.Contains(out, "Revoked all keys") {
		t.Errorf("revoke agent: %d %q", code, out)
	}
	if code, _, errOut := runCmd(t, "agents", "revoke", "ghost", "--db", db); code != exitFailure || !strings.Contains(errOut, `no agent "ghost"`) {
		t.Errorf("revoke ghost: %d %q", code, errOut)
	}
}

func TestAgentsUsageErrors(t *testing.T) {
	db, _, _ := pendingDB(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"agents"}, "stewardd agents list"},
		{[]string{"agents", "frobnicate"}, `unknown agents command "frobnicate"`},
		{[]string{"agents", "approve", "--db", db}, "needs an agent id"},
		{[]string{"agents", "list", "extra", "--db", db}, `unexpected argument "extra"`},
	} {
		if code, _, errOut := runCmd(t, tc.args...); code != exitUsage || !strings.Contains(errOut, tc.want) {
			t.Errorf("%v: %d %q", tc.args, code, errOut)
		}
	}
	if code, _, errOut := runCmd(t, "agents", "list", "--db", "/nonexistent/steward.db"); code != exitFailure || !strings.Contains(errOut, "has StewarD run yet") {
		t.Errorf("missing db: %d %q", code, errOut)
	}
}

func TestUIPrintsLoginLink(t *testing.T) {
	db := filepath.Join(t.TempDir(), "steward.db")
	code, out, errOut := runCmd(t, "ui", "--db", db, "--addr", "127.0.0.1:7480")
	if code != exitOK || !regexp.MustCompile(`^http://127\.0\.0\.1:7480/#login=stwa_[a-z2-7]{52}\n$`).MatchString(out) ||
		!strings.Contains(errOut, "do not share") {
		t.Fatalf("ui: %d %q %q", code, out, errOut)
	}
	tok, _ := os.ReadFile(filepath.Join(filepath.Dir(db), "admin.token"))
	if !strings.HasSuffix(strings.TrimSpace(out), strings.TrimSpace(string(tok))) {
		t.Error("link does not carry the token serve uses")
	}
	if code, out2, _ := runCmd(t, "ui", "--db", db, "--addr", "127.0.0.1:7480"); code != exitOK || out2 != out {
		t.Error("the token changed between runs")
	}
	if code, out, _ := runCmd(t, "ui", "--db", db, "--addr", "[::1]:7474"); code != exitOK || !strings.HasPrefix(out, "http://[::1]:7474/#login=") {
		t.Errorf("ipv6: %q", out)
	}
	if code, _, errOut := runCmd(t, "ui", "--db", db, "--addr", "0.0.0.0:7474"); code != exitUsage || !strings.Contains(errOut, "loopback") {
		t.Errorf("non-loopback: %d %q", code, errOut)
	}
}
