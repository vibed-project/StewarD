package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func currentRuleID(t *testing.T, db, agent string) string {
	t.Helper()
	st, err := openStore(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r, err := st.CurrentRule(context.Background(), ownerID, agent)
	if err != nil {
		t.Fatal(err)
	}
	if r == nil {
		return ""
	}
	return r.ID
}

// Making a rule needs a terminal and the agent id typed again, like
// approving a key: an agent cannot approve its own suggestions in advance.
func TestRulesAddNeedsTerminal(t *testing.T) {
	db, _, _ := pendingDB(t)
	add := []string{"rules", "add", "claude-code", "--categories", "style,preference", "--db", db}

	withTerminal(t, false, "claude-code\n")
	if code, _, errOut := runCmd(t, add...); code != exitFailure || !strings.Contains(errOut, "needs you at a terminal") {
		t.Fatalf("no tty: %d %q", code, errOut)
	}
	withTerminal(t, true, "codex\n")
	if code, _, errOut := runCmd(t, add...); code != exitFailure || !strings.Contains(errOut, "did not match") {
		t.Fatalf("wrong agent typed: %d %q", code, errOut)
	}
	if id := currentRuleID(t, db, "claude-code"); id != "" {
		t.Fatalf("rule created without confirmation: %s", id)
	}

	withTerminal(t, true, "claude-code\n")
	code, out, errOut := runCmd(t, add...)
	if code != exitOK || !strings.Contains(out, "create or update an entry") || !strings.Contains(out, "of category style or preference") ||
		!strings.Contains(out, "up to 10 in any 24 hours") || strings.Contains(out, "Warning") {
		t.Fatalf("add: %d %q %q", code, out, errOut)
	}
	if currentRuleID(t, db, "claude-code") == "" {
		t.Fatal("no rule after add")
	}
}

func TestRulesAddWarnsAboutUserScope(t *testing.T) {
	db, _, _ := pendingDB(t)
	withTerminal(t, true, "claude-code\n")
	code, out, errOut := runCmd(t, "rules", "add", "claude-code", "--categories", "style", "--scopes", "agent,user",
		"--kinds", "create", "--daily-cap", "5", "--expires-in", "30d", "--db", db)
	if code != exitOK || !strings.Contains(out, "Warning: user entries reach every agent") || !strings.Contains(out, "up to 5") ||
		!strings.Contains(out, ", until ") {
		t.Fatalf("add: %d %q %q", code, out, errOut)
	}
}

// Invalid input is refused before anything is asked.
func TestRulesAddRefusesBeforeAsking(t *testing.T) {
	db, _, _ := pendingDB(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--categories", "boundary"}, `category "boundary"`},
		{[]string{"--categories", "style", "--kinds", "delete"}, `kind "delete"`},
		{[]string{"--categories", "style", "--scopes", "org"}, `scope "org"`},
		{[]string{"--categories", "style", "--daily-cap", "99"}, "daily_cap must be 1 to 50"},
		{[]string{"--categories", "style", "--expires-in", "soon"}, "--expires-in"},
		{[]string{}, "needs --categories"},
	} {
		withTerminal(t, true, "claude-code\n")
		args := append([]string{"rules", "add", "claude-code", "--db", db}, tc.args...)
		code, out, errOut := runCmd(t, args...)
		if code == exitOK || !strings.Contains(errOut, tc.want) || strings.Contains(out, "Type the agent id") {
			t.Errorf("%v: %d %q %q", tc.args, code, out, errOut)
		}
	}
	withTerminal(t, true, "ghost\n")
	if code, _, errOut := runCmd(t, "rules", "add", "ghost", "--categories", "style", "--db", db); code != exitFailure ||
		!strings.Contains(errOut, `no agent "ghost"`) {
		t.Errorf("unknown agent: %d %q", code, errOut)
	}
}

func TestRulesListAndRevoke(t *testing.T) {
	db, _, _ := pendingDB(t)
	if code, out, _ := runCmd(t, "rules", "list", "--db", db); code != exitOK || !strings.Contains(out, "No rules") {
		t.Fatalf("empty list: %d %q", code, out)
	}
	withTerminal(t, true, "claude-code\n")
	if code, _, errOut := runCmd(t, "rules", "add", "claude-code", "--categories", "style", "--db", db); code != exitOK {
		t.Fatal(errOut)
	}
	code, out, _ := runCmd(t, "rules", "list", "--db", db)
	if code != exitOK || !strings.Contains(out, "claude-code") || !strings.Contains(out, "active") || !strings.Contains(out, "0/10") {
		t.Fatalf("list: %d %q", code, out)
	}
	code, out, errOut := runCmd(t, "rules", "revoke", "claude-code", "--db", db)
	if code != exitOK || !strings.Contains(out, "Revoked rule") {
		t.Fatalf("revoke: %d %q %q", code, out, errOut)
	}
	if code, _, errOut := runCmd(t, "rules", "revoke", "claude-code", "--db", db); code != exitFailure || !strings.Contains(errOut, "no rule to revoke") {
		t.Errorf("revoke twice: %d %q", code, errOut)
	}
	code, out, _ = runCmd(t, "rules", "list", "claude-code", "--json", "--db", db)
	var got struct {
		Rules []struct {
			Active    bool    `json:"active"`
			RevokedAt *string `json:"revoked_at"`
		} `json:"rules"`
	}
	if err := json.Unmarshal([]byte(out), &got); code != exitOK || err != nil || len(got.Rules) != 1 || got.Rules[0].Active || got.Rules[0].RevokedAt == nil {
		t.Fatalf("json list: %d %v %q", code, err, out)
	}
	if code, _, _ := runCmd(t, "rules", "frobnicate", "--db", db); code != exitUsage {
		t.Errorf("unknown subcommand: %d", code)
	}
}
