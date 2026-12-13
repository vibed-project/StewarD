package mcpserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/resolve"
	"github.com/vibed-project/StewarD/internal/rules"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

func call(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any, out any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError && out != nil {
		b, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("structured content: %v (%s)", err, b)
		}
	}
	return res
}

func text(res *mcp.CallToolResult) string {
	if len(res.Content) == 0 {
		return ""
	}
	return res.Content[0].(*mcp.TextContent).Text
}

func addTyped(t *testing.T, st *sqlite.Store, s profile.Scope, c profile.Category, txt, schema, data string) profile.Entry {
	t.Helper()
	v := profile.Value{Text: txt}
	if data != "" {
		v.Data = json.RawMessage(data)
	}
	e, err := st.CreateEntry(ctx, "local", profile.Entry{Scope: s, Category: c, Value: v, Schema: json.RawMessage(schema),
		Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestProposeUpdateTool(t *testing.T) {
	st := openStore(t)
	cs := connect(t, st, "claude-code", "c")
	_, v := callResolve(t, cs, "p")
	style := v.Entries[1] // user style "Short answers."

	var out ProposeOutput
	res := call(t, cs, "propose_update", map[string]any{
		"kind": "update", "target_entry_id": style.ID, "target_version": style.Version,
		"entry":  map[string]any{"scope": "user", "category": "style", "key": "length", "value": map[string]any{"text": "Very short answers."}, "sensitivity": "normal"},
		"reason": "you asked for shorter answers twice",
	}, &out)
	if res.IsError || out.Status != "pending" || out.ProposalID == "" || !strings.Contains(text(res), out.ProposalID) {
		t.Fatalf("result %+v out %+v", res, out)
	}
	ps, _ := st.ListProposals(ctx, "local", store.ProposalFilter{})
	if len(ps) != 1 || ps[0].AgentID != "claude-code" || ps[0].Draft.Value.Text != "Very short answers." || ps[0].TargetVersion != style.Version {
		t.Errorf("stored = %+v", ps)
	}
	// Proposing changed no entry and wrote no ledger record beyond the resolve.
	if _, v2 := callResolve(t, cs, "p"); v2.Entries[1].Value.Text != "Short answers." {
		t.Errorf("entry changed before approval: %+v", v2.Entries[1])
	}

	// A typed create passes through schema and data.
	res = call(t, cs, "propose_update", map[string]any{
		"kind": "create", "reason": "seen in review",
		"entry": map[string]any{"scope": "agent:claude-code", "category": "expectation", "sensitivity": "normal",
			"value":  map[string]any{"text": "Tests pass.", "data": map[string]any{"items": []any{map[string]any{"id": "tests", "text": "Tests pass"}}}},
			"schema": map[string]any{"template": "checklist"}},
	}, &out)
	if res.IsError {
		t.Fatalf("typed create: %s", text(res))
	}

	var codexStyle string // not visible to claude-code
	entries, _ := st.ListEntries(ctx, "local", store.ListOptions{})
	for _, e := range entries {
		if e.Scope == profile.AgentScope("codex") {
			codexStyle = e.ID
		}
	}
	before, _ := st.ListProposals(ctx, "local", store.ProposalFilter{})
	for name, args := range map[string]map[string]any{
		"invisible target": {"kind": "delete", "target_entry_id": codexStyle, "target_version": 1, "reason": "r"},
		"no reason":        {"kind": "delete", "target_entry_id": style.ID, "target_version": 1},
		"bad kind":         {"kind": "merge", "reason": "r"},
		"create no entry":  {"kind": "create", "reason": "r"},
		"other agent scope": {"kind": "create", "reason": "r",
			"entry": map[string]any{"scope": "agent:codex", "category": "style", "value": map[string]any{"text": "x"}, "sensitivity": "normal"}},
		"invalid typed data": {"kind": "create", "reason": "r",
			"entry": map[string]any{"scope": "user", "category": "expectation", "value": map[string]any{"text": "x", "data": map[string]any{}},
				"schema": map[string]any{"template": "checklist"}, "sensitivity": "normal"}},
		"extra field": {"kind": "delete", "target_entry_id": style.ID, "target_version": 1, "reason": "r", "force": true},
	} {
		res := call(t, cs, "propose_update", args, nil)
		if !res.IsError {
			t.Errorf("%s: accepted", name)
		}
		if strings.Contains(text(res), "Detailed answers.") {
			t.Errorf("%s: refusal leaks content: %s", name, text(res))
		}
	}
	if after, _ := st.ListProposals(ctx, "local", store.ProposalFilter{}); len(after) != len(before) {
		t.Errorf("refusals stored proposals: %d -> %d", len(before), len(after))
	}

	// A pending client may not propose.
	key, _ := identity.MintKey()
	identity.RegisterStdioKey(ctx, st, "local", "newbie", key, "")
	pending := connectWithKey(t, st, "newbie", key, "c")
	if res := call(t, pending, "propose_update", map[string]any{"kind": "create", "reason": "r",
		"entry": map[string]any{"scope": "user", "category": "style", "value": map[string]any{"text": "x"}, "sensitivity": "normal"}}, nil); !res.IsError {
		t.Error("pending client proposed")
	}
}

const checklistSchema = `{"template":"checklist"}`
const checklistData = `{"items":[{"id":"tests","text":"Tests pass"},{"id":"docs","text":"Docs updated"}]}`

func TestCheckOutcomeTool(t *testing.T) {
	st := openStore(t)
	dod := addTyped(t, st, profile.UserScope(), profile.CategoryExpectation, "Tests pass and docs are updated.", checklistSchema, checklistData)
	free := addTyped(t, st, profile.UserScope(), profile.CategoryExpectation, "Be thorough.", "null", "")
	cs := connect(t, st, "claude-code", "Claude Code")

	// resolve shows ids and the typed form, so the agent can check.
	res, _ := callResolve(t, cs, "p")
	for _, want := range []string{"(id " + dod.ID + ", version 1)", "form: template checklist, data " + checklistData + "; checkable with check_outcome", "call check_outcome"} {
		if !strings.Contains(text(res), want) {
			t.Errorf("resolve text missing %q:\n%s", want, text(res))
		}
	}

	var r resolve.CheckResult
	res = call(t, cs, "check_outcome", map[string]any{"expectation_id": dod.ID, "result": map[string]any{"done": []string{"tests"}}}, &r)
	if res.IsError || r.Outcome != "fail" || *r.ErrorCount != 1 || r.Expectation.ID != dod.ID || r.AccessEventID == "" {
		t.Fatalf("fail check: %s %+v", text(res), r)
	}
	if !strings.Contains(text(res), `missing item "docs"`) || !strings.Contains(text(res), "FAIL") {
		t.Errorf("fail text = %s", text(res))
	}
	res = call(t, cs, "check_outcome", map[string]any{"expectation_id": dod.ID, "result": map[string]any{"done": []string{"tests", "docs"}}}, &r)
	if res.IsError || r.Outcome != "pass" || *r.ErrorCount != 0 || !strings.Contains(text(res), "PASS") {
		t.Fatalf("pass check: %s %+v", text(res), r)
	}
	evs := events(t, st)
	if n := len(evs); n != 3 || evs[1].Kind != ledger.KindCheck || evs[1].Outcome != ledger.OutcomeFail || evs[2].Outcome != ledger.OutcomePass || evs[2].Client != "Claude Code" {
		t.Errorf("events = %+v", evs)
	}

	res = call(t, cs, "check_outcome", map[string]any{"expectation_id": free.ID, "result": map[string]any{}}, &r)
	if res.IsError || r.Outcome != resolve.OutcomeNotCheckable || !strings.Contains(text(res), "Not checkable") {
		t.Errorf("free text: %s %+v", text(res), r)
	}
	for name, args := range map[string]map[string]any{
		"no result":   {"expectation_id": dod.ID},
		"bad shape":   {"expectation_id": dod.ID, "result": map[string]any{"done": "all"}},
		"unknown id":  {"expectation_id": "01NOPE", "result": map[string]any{}},
		"extra field": {"expectation_id": dod.ID, "result": map[string]any{}, "note": "x"},
	} {
		if res := call(t, cs, "check_outcome", args, nil); !res.IsError {
			t.Errorf("%s: accepted", name)
		}
	}
	if n := len(events(t, st)); n != 3 {
		t.Errorf("not_checkable or refusals recorded events: %d", n)
	}
	if res := ledger.Verify(events(t, st), nil); !res.OK {
		t.Errorf("verify = %+v", res)
	}
}

func TestCheckOutcomeOverHTTPUsesTheKeysAgentAndWorkspace(t *testing.T) {
	st := openStore(t)
	ws := addTyped(t, st, profile.WorkspaceScope("kontor"), profile.CategoryExpectation, "Small PRs.",
		`{"template":"numeric_limit"}`, `{"metric":"pr.changed_lines","unit":"lines","bound":"max","value":400}`)
	url := httpServer(t, st).URL
	key := approvedKey(t, st, "codex")

	var r resolve.CheckResult
	cs := connectHTTP(t, url, http.Header{"Authorization": {"Bearer " + key}, HeaderWorkspace: {"kontor"}})
	if res := call(t, cs, "check_outcome", map[string]any{"expectation_id": ws.ID, "result": map[string]any{"value": 412}}, &r); res.IsError || r.Outcome != "fail" {
		t.Fatalf("check: %s %+v", text(res), r)
	}
	if ev := events(t, st)[0]; ev.AgentID != "codex" || ev.WorkspaceID != "kontor" || ev.Kind != ledger.KindCheck {
		t.Errorf("event = %+v", ev)
	}
	// Another workspace cannot see it; without a key nothing is allowed.
	other := connectHTTP(t, url, http.Header{"Authorization": {"Bearer " + key}, HeaderWorkspace: {"vibed"}})
	if res := call(t, other, "check_outcome", map[string]any{"expectation_id": ws.ID, "result": map[string]any{"value": 1}}, nil); !res.IsError {
		t.Error("other workspace checked")
	}
	keyless := connectHTTP(t, url, http.Header{HeaderAgent: {"codex"}})
	if res := call(t, keyless, "check_outcome", map[string]any{"expectation_id": ws.ID, "result": map[string]any{"value": 1}}, nil); !res.IsError {
		t.Error("keyless checked")
	}
	if n := len(events(t, st)); n != 1 {
		t.Errorf("events = %d", n)
	}
}

// When the user's approval rule approves a suggestion, the result says
// approved and names the written entry (spec/mcp.md).
func TestProposeUpdateApprovedByRule(t *testing.T) {
	st := openStore(t)
	cs := connect(t, st, "claude-code", "c")
	r, err := rules.New(rules.Input{AgentID: "claude-code", Kinds: []string{"create"}, Categories: []string{"style"},
		Scopes: []string{"agent"}}, "01RULE0000000000000000000A", "local", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReplaceRule(ctx, r); err != nil {
		t.Fatal(err)
	}
	var out ProposeOutput
	res := call(t, cs, "propose_update", map[string]any{"kind": "create", "reason": "seen twice",
		"entry": map[string]any{"scope": "agent:claude-code", "category": "style", "value": map[string]any{"text": "Prefers tables."}},
	}, &out)
	if res.IsError || out.Status != "approved" || out.EntryID == "" || out.Version != 1 ||
		!strings.Contains(text(res), "Approved by the user's rule") || !strings.Contains(text(res), out.ProposalID) {
		t.Fatalf("result %s out %+v", text(res), out)
	}
	e, err := st.GetEntry(ctx, "local", out.EntryID)
	if err != nil || e.Value.Text != "Prefers tables." || e.Source != "agent_proposal:claude-code" {
		t.Errorf("entry = %+v %v", e, err)
	}
}
