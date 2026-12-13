//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibed-project/StewarD/internal/oidcfake"
)

// propose calls propose_update and returns the structured result, or nil
// and the error text for a tool error.
func propose(t *testing.T, ctx context.Context, cs *mcp.ClientSession, args map[string]any) (map[string]any, string) {
	t.Helper()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "propose_update", Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		return nil, res.Content[0].(*mcp.TextContent).Text
	}
	out, _ := res.StructuredContent.(map[string]any)
	return out, ""
}

func createArgs(scope, category, key, text string) map[string]any {
	e := map[string]any{"scope": scope, "category": category, "value": map[string]any{"text": text}}
	if key != "" {
		e["key"] = key
	}
	return map[string]any{"kind": "create", "reason": "seen twice", "entry": e}
}

type ruleOut struct {
	ID          string  `json:"id"`
	Active      bool    `json:"active"`
	Approved24h int     `json:"approved_24h"`
	LastUsedAt  *string `json:"last_used_at"`
	RevokedAt   *string `json:"revoked_at"`
}

// TestM7ApprovalRules runs the M7 done criteria in local mode against the
// binary with a real stdio client: a rule approves matching suggestions at
// once and the agent is told so; boundaries, deletes, restricted entries,
// other scopes and categories, and anything beyond the daily cap wait;
// undo restores; revoking the rule, the grant or the agent stops further
// approvals; the CLI refuses to add a rule without a terminal.
func TestM7ApprovalRules(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	db := filepath.Join(t.TempDir(), "steward.db")
	cfg := t.TempDir()
	base, _ := startServe(t, db)

	codex := stdioClient(t, ctx, db, cfg, "codex", "Codex")
	v := resolveVia(t, ctx, codex, "first contact")
	approvePending(t, base, map[string]string{"codex": v.Access.KeyFingerprint})

	// An agent (or anything without a terminal) cannot add a rule.
	cmd := exec.Command(bin, "rules", "add", "codex", "--categories", "style", "--db", db)
	cmd.Stdin = strings.NewReader("codex\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err == nil || !strings.Contains(stderr.String(), "needs you at a terminal") {
		t.Fatalf("rules add without a terminal: %v %s", err, stderr.String())
	}

	// The user's rule, as the web UI creates it.
	var rule ruleOut
	if code := doJSON(t, "POST", base+"/v1/rules", map[string]any{"agent_id": "codex", "kinds": []string{"create", "update"},
		"categories": []string{"style", "preference"}, "scopes": []string{"agent"}, "daily_cap": 3}, &rule); code != 201 || !rule.Active {
		t.Fatalf("create rule: %d %+v", code, rule)
	}
	byRule := "rule:" + rule.ID

	// 1. A matching suggestion is approved at once; the agent is told so
	// and its next resolve has the entry.
	p1, errText := propose(t, ctx, codex, createArgs("agent:codex", "style", "diffs", "Show code changes as unified diffs."))
	if p1 == nil || p1["status"] != "approved" || p1["version"] != float64(1) || !strings.Contains(p1["message"].(string), "Approved by the user's rule") {
		t.Fatalf("matching create: %v %s", p1, errText)
	}
	entryID := p1["entry_id"].(string)
	if v := resolveVia(t, ctx, codex, "after the rule"); !strings.Contains(texts(v), "Show code changes as unified diffs.") {
		t.Errorf("resolve after the rule: %s", texts(v))
	}
	p2, _ := propose(t, ctx, codex, map[string]any{"kind": "update", "target_entry_id": entryID, "target_version": 1, "reason": "again",
		"entry": map[string]any{"scope": "agent:codex", "category": "style", "key": "diffs", "value": map[string]any{"text": "Unified diffs, three lines of context."}}})
	if p2 == nil || p2["status"] != "approved" || p2["version"] != float64(2) {
		t.Fatalf("matching update: %v", p2)
	}
	var entry struct {
		Source  string `json:"source"`
		Version int    `json:"version"`
		Value   struct {
			Text string `json:"text"`
		} `json:"value"`
		DeletedAt *string `json:"deleted_at"`
	}
	if doJSON(t, "GET", base+"/v1/entries/"+entryID, nil, &entry); entry.Source != "agent_proposal:codex" || entry.Version != 2 {
		t.Errorf("entry written by the rule: %+v", entry)
	}

	// 2. Never automatic: each of these waits for the user.
	for name, args := range map[string]map[string]any{
		"boundary":       createArgs("agent:codex", "boundary", "", "Never run git push."),
		"other category": createArgs("agent:codex", "context", "", "Works on StewarD."),
		"user scope":     createArgs("user", "style", "", "Short answers."),
		"delete":         {"kind": "delete", "target_entry_id": entryID, "target_version": 2, "reason": "obsolete"},
		"restricted": {"kind": "create", "reason": "r", "entry": map[string]any{"scope": "agent:codex", "category": "style",
			"value": map[string]any{"text": "Private style."}, "sensitivity": "restricted"}},
	} {
		if p, errText := propose(t, ctx, codex, args); p == nil || p["status"] != "pending" || p["entry_id"] != nil {
			t.Errorf("%s: %v %s, want pending", name, p, errText)
		}
	}
	// The third approval reaches the cap; the fourth waits.
	p3, _ := propose(t, ctx, codex, createArgs("agent:codex", "preference", "pm", "Uses pnpm."))
	if p3 == nil || p3["status"] != "approved" {
		t.Fatalf("third: %v", p3)
	}
	if p, _ := propose(t, ctx, codex, createArgs("agent:codex", "preference", "lang", "Go first.")); p == nil || p["status"] != "pending" {
		t.Errorf("beyond the cap: %v", p)
	}
	var rules struct{ Rules []ruleOut }
	if doJSON(t, "GET", base+"/v1/rules?agent=codex", nil, &rules); len(rules.Rules) != 1 || rules.Rules[0].Approved24h != 3 || rules.Rules[0].LastUsedAt == nil {
		t.Errorf("rule usage: %+v", rules.Rules)
	}
	var props struct {
		Proposals []struct {
			ID        string `json:"id"`
			Status    string `json:"status"`
			DecidedBy string `json:"decided_by"`
		}
	}
	doJSON(t, "GET", base+"/v1/proposals?status=approved", nil, &props)
	if len(props.Proposals) != 3 {
		t.Errorf("approved proposals: %+v", props.Proposals)
	}
	for _, p := range props.Proposals {
		if p.DecidedBy != byRule {
			t.Errorf("proposal %s decided by %q, want %q", p.ID, p.DecidedBy, byRule)
		}
	}

	// 3. Undo: the update goes back to the previous content as the user's
	// write; the created entry is deleted.
	var undone struct {
		Proposal struct {
			Status string `json:"status"`
		} `json:"proposal"`
	}
	if code := doJSON(t, "POST", base+"/v1/proposals/"+p2["proposal_id"].(string)+"/undo", nil, &undone); code != 200 || undone.Proposal.Status != "undone" {
		t.Fatalf("undo update: %d %+v", code, undone)
	}
	if doJSON(t, "GET", base+"/v1/entries/"+entryID, nil, &entry); entry.Version != 3 || entry.Source != "user" || entry.Value.Text != "Show code changes as unified diffs." {
		t.Errorf("after undo: %+v", entry)
	}
	if code := doJSON(t, "POST", base+"/v1/proposals/"+p3["proposal_id"].(string)+"/undo", nil, nil); code != 200 {
		t.Fatalf("undo create: %d", code)
	}
	if v := resolveVia(t, ctx, codex, "after undo"); strings.Contains(texts(v), "Uses pnpm.") || strings.Contains(texts(v), "three lines") {
		t.Errorf("resolve after undo: %s", texts(v))
	}
	// Undone approvals still count: the cap is still reached.
	if p, _ := propose(t, ctx, codex, createArgs("agent:codex", "preference", "editor", "Uses Helix.")); p == nil || p["status"] != "pending" {
		t.Errorf("after undo, beyond the cap: %v", p)
	}

	// 4. Revoking stops further approvals at once: the rule, then the
	// grant, then the agent (which revokes its rule).
	var r2 ruleOut
	doJSON(t, "POST", base+"/v1/rules", map[string]any{"agent_id": "codex", "kinds": []string{"create"},
		"categories": []string{"style"}, "scopes": []string{"agent"}}, &r2)
	if p, _ := propose(t, ctx, codex, createArgs("agent:codex", "style", "", "Uses tables.")); p == nil || p["status"] != "approved" {
		t.Fatalf("new rule: %v", p)
	}
	if code := doJSON(t, "DELETE", base+"/v1/rules/"+r2.ID, nil, nil); code != 200 {
		t.Fatalf("revoke rule: %d", code)
	}
	if p, _ := propose(t, ctx, codex, createArgs("agent:codex", "style", "", "Uses lists.")); p == nil || p["status"] != "pending" {
		t.Errorf("after revoking the rule: %v", p)
	}
	var r3 ruleOut
	doJSON(t, "POST", base+"/v1/rules", map[string]any{"agent_id": "codex", "kinds": []string{"create"},
		"categories": []string{"style"}, "scopes": []string{"agent"}}, &r3)
	revokeGrant(t, base, "codex")
	if p, errText := propose(t, ctx, codex, createArgs("agent:codex", "style", "", "Emoji ok.")); p != nil || errText == "" {
		t.Errorf("after revoking the grant: %v", p)
	}
	if code := doJSON(t, "POST", base+"/v1/agents/codex/revoke", nil, nil); code != 200 {
		t.Fatalf("revoke agent: %d", code)
	}
	doJSON(t, "GET", base+"/v1/rules?agent=codex", nil, &rules)
	for _, r := range rules.Rules {
		if r.Active || r.RevokedAt == nil {
			t.Errorf("rule %s still active after revoking the agent", r.ID)
		}
	}

	// The CLI shows the same rules, read from the database.
	out, err := exec.Command(bin, "rules", "list", "codex", "--db", db).CombinedOutput()
	if err != nil || strings.Count(string(out), "revoked") != 3 || !strings.Contains(string(out), "3/3") {
		t.Errorf("rules list: %v\n%s", err, out)
	}
}

// TestM7SharedRules: in shared mode a rule is its user's. Ada's rule
// approves her agent's suggestion; Bo's agent with the same agent id waits;
// Bo can neither see nor revoke Ada's rule nor undo her change; a client
// key cannot create rules.
func TestM7SharedRules(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	s := startShared(t)
	ada := s.signIn(t, oidcfake.Identity{Subject: "ada", Name: "Ada", Groups: []string{"steward-admins"}})
	bo := s.signIn(t, oidcfake.Identity{Subject: "bo", Name: "Bo"})

	var adaKey, boKey struct {
		Key string `json:"key"`
	}
	if code := s.call(t, "POST", "/v1/agents", ada, map[string]any{"agent_id": "codex"}, &adaKey); code != 201 {
		t.Fatalf("ada's key: %d", code)
	}
	if code := s.call(t, "POST", "/v1/agents", bo, map[string]any{"agent_id": "codex"}, &boKey); code != 201 {
		t.Fatalf("bo's key: %d", code)
	}
	adaAgent := httpClient(t, ctx, s.base, adaKey.Key, "codex")
	boAgent := remoteClient(t, ctx, s.base, boKey.Key, "codex")

	ruleBody := map[string]any{"agent_id": "codex", "kinds": []string{"create"}, "categories": []string{"style"}, "scopes": []string{"agent"}}
	if code := s.call(t, "POST", "/v1/rules", "Bearer "+adaKey.Key, ruleBody, nil); code != 401 {
		t.Errorf("a client key creates a rule: %d", code)
	}
	var rule ruleOut
	if code := s.call(t, "POST", "/v1/rules", ada, ruleBody, &rule); code != 201 {
		t.Fatalf("ada's rule: %d", code)
	}

	pa, errText := propose(t, ctx, adaAgent, createArgs("agent:codex", "style", "", "Ada: tables please."))
	if pa == nil || pa["status"] != "approved" {
		t.Fatalf("ada's agent: %v %s", pa, errText)
	}
	pb, errText := propose(t, ctx, boAgent, createArgs("agent:codex", "style", "", "Bo: lists please."))
	if pb == nil || pb["status"] != "pending" {
		t.Fatalf("bo's agent: %v %s", pb, errText)
	}
	if v := resolveVia(t, ctx, adaAgent, "ada"); !has(v, "Ada: tables please.") {
		t.Errorf("ada's resolve: %s", texts(v))
	}
	if v := resolveVia(t, ctx, boAgent, "bo"); has(v, "Ada: tables please.") || has(v, "Bo: lists please.") {
		t.Errorf("bo's resolve: %s", texts(v))
	}

	var rules struct{ Rules []ruleOut }
	if s.call(t, "GET", "/v1/rules", bo, nil, &rules); len(rules.Rules) != 0 {
		t.Errorf("bo sees rules: %+v", rules.Rules)
	}
	if code := s.call(t, "DELETE", "/v1/rules/"+rule.ID, bo, nil, nil); code != 404 {
		t.Errorf("bo revokes ada's rule: %d", code)
	}
	pid := pa["proposal_id"].(string)
	if code := s.call(t, "POST", "/v1/proposals/"+pid+"/undo", bo, nil, nil); code != 404 {
		t.Errorf("bo undoes ada's change: %d", code)
	}
	if code := s.call(t, "POST", "/v1/proposals/"+pid+"/undo", ada, nil, nil); code != 200 {
		t.Fatalf("ada undoes: %d", code)
	}
	if v := resolveVia(t, ctx, adaAgent, "ada after undo"); has(v, "Ada: tables please.") {
		t.Errorf("ada's resolve after undo: %s", texts(v))
	}
	if s.call(t, "GET", "/v1/rules", ada, nil, &rules); len(rules.Rules) != 1 || rules.Rules[0].Approved24h != 1 {
		t.Errorf("ada's rules: %+v", rules.Rules)
	}
}
