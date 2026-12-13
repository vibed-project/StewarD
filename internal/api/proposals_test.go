package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vibed-project/StewarD/internal/consent"
	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/proposals"
	"github.com/vibed-project/StewarD/internal/resolve"
	"github.com/vibed-project/StewarD/internal/store"
)

// approvedAgent issues an approved key with the default grant.
func approvedAgent(t *testing.T, e *env, agent string) identity.Caller {
	t.Helper()
	k, _, err := identity.IssueKey(ctx, e.st, "local", agent, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.ReplaceGrant(ctx, grants.Default("G-"+agent, "local", agent, time.Now())); err != nil {
		t.Fatal(err)
	}
	return identity.Caller{AgentID: agent, Key: k}
}

func propose(t *testing.T, e *env, c identity.Caller, in proposals.Input) store.Proposal {
	t.Helper()
	p, err := proposals.New(e.st, "local").Propose(ctx, c, in)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

type detail struct {
	Proposal store.Proposal `json:"proposal"`
	Base     *profile.Entry `json:"base"`
	Current  *profile.Entry `json:"current"`
}

type approved struct {
	Proposal store.Proposal `json:"proposal"`
	Entry    profile.Entry  `json:"entry"`
}

func TestProposalEndpoints(t *testing.T) {
	e := setup(t)
	tone := e.create(entry("user", "style", "tone", "Brief."))
	c := approvedAgent(t, e, "claude-code")
	draft := &store.EntryDraft{Scope: profile.UserScope(), Category: profile.CategoryStyle, Key: "tone",
		Value: profile.Value{Text: "Very brief."}, Sensitivity: profile.SensitivityNormal}
	upd := propose(t, e, c, proposals.Input{Kind: store.ProposeUpdate, TargetEntryID: tone.ID, TargetVersion: 1, Draft: draft, Reason: "asked twice"})
	crt := propose(t, e, c, proposals.Input{Kind: store.ProposeCreate, Reason: "seen in review", Draft: &store.EntryDraft{
		Scope: profile.AgentScope("claude-code"), Category: profile.CategoryExpectation, Value: profile.Value{Text: "Tests pass.",
			Data: json.RawMessage(`{"items":[{"id":"tests","text":"Tests pass"}]}`)}, Schema: json.RawMessage(`{"template":"checklist"}`),
		Sensitivity: profile.SensitivityNormal}})

	// List, newest first, with filters.
	var list struct{ Proposals []store.Proposal }
	if code := e.do("GET", "/v1/proposals?status=pending", nil, &list); code != 200 || len(list.Proposals) != 2 || list.Proposals[0].ID != crt.ID {
		t.Fatalf("list: %d %+v", code, list.Proposals)
	}
	if e.do("GET", "/v1/proposals?agent=codex", nil, &list); len(list.Proposals) != 0 || list.Proposals == nil {
		t.Errorf("agent filter: %+v", list.Proposals)
	}
	var eb errBody
	if code := e.do("GET", "/v1/proposals?status=open", nil, &eb); code != 400 || eb.Error.Code != "invalid" {
		t.Errorf("bad status: %d %+v", code, eb)
	}

	// Detail with diff bases; a create has none.
	var d detail
	if code := e.do("GET", "/v1/proposals/"+upd.ID, nil, &d); code != 200 || d.Base == nil || d.Base.Value.Text != "Brief." ||
		d.Current == nil || d.Current.Version != 1 || d.Proposal.Draft.Value.Text != "Very brief." {
		t.Fatalf("detail: %d %+v", code, d)
	}
	var raw map[string]any
	e.do("GET", "/v1/proposals/"+crt.ID, nil, &raw)
	if raw["base"] != nil || raw["current"] != nil || raw["proposal"] == nil {
		t.Errorf("create detail = %v", raw)
	}
	if code := e.do("GET", "/v1/proposals/01NOPE", nil, &eb); code != 404 {
		t.Errorf("unknown: %d", code)
	}

	// The user changes the entry: approving the update is stale.
	var cur profile.Entry
	e.do("PUT", "/v1/entries/"+tone.ID, map[string]any{"scope": "user", "category": "style", "key": "tone",
		"value": map[string]any{"text": "Brief, please."}, "version": 1}, &cur)
	if code := e.do("POST", "/v1/proposals/"+upd.ID+"/approve", nil, &eb); code != 409 || eb.Error.Code != "stale" ||
		!strings.Contains(eb.Error.Message, "version 2") {
		t.Fatalf("stale approve: %d %+v", code, eb)
	}
	e.do("GET", "/v1/proposals/"+upd.ID, nil, &d)
	if d.Proposal.Status != store.ProposalStale || d.Current.Version != 2 || d.Base.Version != 1 {
		t.Errorf("after stale: %+v", d)
	}
	// Approve with the user's edit, onto the current version.
	var ap approved
	edit := map[string]any{"scope": "user", "category": "style", "key": "tone", "value": map[string]any{"text": "Very brief, please."}}
	if code := e.do("POST", "/v1/proposals/"+upd.ID+"/approve", map[string]any{"draft": edit, "rebase": true}, &ap); code != 200 {
		t.Fatalf("rebase approve: %d", code)
	}
	if ap.Entry.Version != 3 || ap.Entry.Value.Text != "Very brief, please." || ap.Entry.Source != "agent_proposal:claude-code" ||
		ap.Proposal.Status != store.ProposalApproved || ap.Proposal.ResultEntryID != tone.ID || ap.Proposal.ResultVersion != 3 {
		t.Errorf("approved = %+v", ap)
	}
	if code := e.do("POST", "/v1/proposals/"+upd.ID+"/reject", nil, &eb); code != 409 || eb.Error.Code != "invalid_state" {
		t.Errorf("decide twice: %d %+v", code, eb)
	}

	// Edits follow the entry rules.
	for name, body := range map[string]map[string]any{
		"org scope":     {"draft": map[string]any{"scope": "org", "category": "style", "value": map[string]any{"text": "x"}}},
		"version set":   {"draft": map[string]any{"scope": "user", "category": "style", "value": map[string]any{"text": "x"}, "version": 1}},
		"invalid typed": {"draft": map[string]any{"scope": "user", "category": "expectation", "value": map[string]any{"text": "x", "data": map[string]any{}}, "schema": map[string]any{"template": "checklist"}}},
		"unknown field": {"approve": true},
	} {
		if code := e.do("POST", "/v1/proposals/"+crt.ID+"/approve", body, &eb); code != 400 {
			t.Errorf("%s: %d %+v", name, code, eb)
		}
	}
	// Approve the typed create as proposed.
	if code := e.do("POST", "/v1/proposals/"+crt.ID+"/approve", nil, &ap); code != 200 || ap.Entry.Version != 1 ||
		string(ap.Entry.Schema) != `{"template":"checklist"}` || ap.Entry.Scope != profile.AgentScope("claude-code") {
		t.Fatalf("approve create: %d %+v", code, ap)
	}

	// Reject writes nothing.
	del := propose(t, e, c, proposals.Input{Kind: store.ProposeDelete, TargetEntryID: ap.Entry.ID, TargetVersion: 1, Reason: "obsolete"})
	var rej store.Proposal
	if code := e.do("POST", "/v1/proposals/"+del.ID+"/reject", nil, &rej); code != 200 || rej.Status != store.ProposalRejected {
		t.Errorf("reject: %d %+v", code, rej)
	}
	if got, _ := e.st.GetEntry(ctx, "local", ap.Entry.ID); got.Deleted() || got.Version != 1 {
		t.Errorf("reject changed the entry: %+v", got)
	}
	// Proposals never touch the ledger.
	if evs, _ := e.st.ListEvents(ctx, "local", store.LedgerFilter{}); len(evs) != 0 {
		t.Errorf("proposals wrote %d events", len(evs))
	}
}

func TestTypedEntriesThroughTheAPI(t *testing.T) {
	e := setup(t)
	in := entry("user", "boundary", "git", "Never push to main.")
	in["schema"] = map[string]any{"template": "forbidden_actions"}
	in["value"] = map[string]any{"text": "Never push to main.", "data": map[string]any{"actions": []string{"git.push:main"}}}
	got := e.create(in)
	if string(got.Schema) != `{"template":"forbidden_actions"}` || string(got.Value.Data) != `{"actions":["git.push:main"]}` {
		t.Errorf("typed entry = %+v", got)
	}
	in["value"] = map[string]any{"text": "x", "data": map[string]any{"actions": []string{}}}
	var eb errBody
	if code := e.do("POST", "/v1/entries", in, &eb); code != 400 || eb.Error.Code != "invalid" {
		t.Errorf("invalid data: %d %+v", code, eb)
	}
}

func TestLedgerKindFilterAndAgentCounts(t *testing.T) {
	e := setup(t)
	dod := e.create(map[string]any{"scope": "user", "category": "expectation", "schema": map[string]any{"template": "checklist"},
		"value": map[string]any{"text": "Tests pass.", "data": map[string]any{"items": []any{map[string]any{"id": "tests", "text": "Tests pass"}}}}})
	c := approvedAgent(t, e, "claude-code")
	svc := resolve.New(e.st, "local")
	if _, err := svc.Resolve(ctx, c, "task"); err != nil {
		t.Fatal(err)
	}
	for _, res := range []string{`{"done":["tests"]}`, `{"done":[]}`} {
		if _, err := svc.CheckOutcome(ctx, c, dod.ID, json.RawMessage(res)); err != nil {
			t.Fatal(err)
		}
	}
	propose(t, e, c, proposals.Input{Kind: store.ProposeDelete, TargetEntryID: dod.ID, TargetVersion: 1, Reason: "done"})

	var f struct{ Events []ledger.Event }
	if e.do("GET", "/v1/ledger?kind=check", nil, &f); len(f.Events) != 2 || f.Events[0].Outcome != ledger.OutcomePass ||
		f.Events[1].Outcome != ledger.OutcomeFail || *f.Events[1].ErrorCount != 1 {
		t.Errorf("checks: %+v", f.Events)
	}
	if e.do("GET", "/v1/ledger?kind=read", nil, &f); len(f.Events) != 1 || f.Events[0].Kind != "" {
		t.Errorf("reads: %+v", f.Events)
	}
	if e.do("GET", "/v1/ledger?kind=check&agent=codex", nil, &f); f.Events == nil || len(f.Events) != 0 {
		t.Errorf("empty filter: %+v", f.Events)
	}
	var eb errBody
	if code := e.do("GET", "/v1/ledger?kind=write", nil, &eb); code != http.StatusBadRequest {
		t.Errorf("bad kind: %d", code)
	}

	var out struct{ Agents []consent.Agent }
	e.do("GET", "/v1/agents", nil, &out)
	if len(out.Agents) != 1 || out.Agents[0].Reads != 1 || out.Agents[0].Checks != 2 || out.Agents[0].Attempts != 0 || out.Agents[0].PendingProposals != 1 {
		t.Errorf("agent = %+v", out.Agents)
	}
}

// POST /v1/proposals/{id}/undo (spec/proposals.md, Undo).
func TestUndoEndpoint(t *testing.T) {
	e := setup(t)
	c := approvedAgent(t, e, "codex")
	var r ruleBody
	if code := e.do("POST", "/v1/rules", map[string]any{"agent_id": "codex", "kinds": []string{"create", "update"},
		"categories": []string{"style"}, "scopes": []string{"agent"}}, &r); code != http.StatusCreated {
		t.Fatalf("rule: %d", code)
	}
	tone := e.create(entry("agent:codex", "style", "tone", "Brief."))
	d := &store.EntryDraft{Scope: profile.AgentScope("codex"), Category: profile.CategoryStyle, Key: "tone",
		Value: profile.Value{Text: "Very brief."}, Sensitivity: profile.SensitivityNormal}
	byRule := propose(t, e, c, proposals.Input{Kind: store.ProposeUpdate, TargetEntryID: tone.ID, TargetVersion: 1, Draft: d, Reason: "asked twice"})
	if byRule.Status != store.ProposalApproved || byRule.DecidedBy != "rule:"+r.ID {
		t.Fatalf("not approved by the rule: %+v", byRule)
	}

	var un approved
	if code := e.do("POST", "/v1/proposals/"+byRule.ID+"/undo", nil, &un); code != http.StatusOK ||
		un.Proposal.Status != store.ProposalUndone || un.Proposal.DecidedBy != "rule:"+r.ID ||
		un.Entry.Version != 3 || un.Entry.Value.Text != "Brief." || un.Entry.Source != profile.SourceUser {
		t.Fatalf("undo: %d %+v", code, un)
	}
	var eb errBody
	if code := e.do("POST", "/v1/proposals/"+byRule.ID+"/undo", nil, &eb); code != http.StatusConflict || eb.Error.Code != "invalid_state" {
		t.Errorf("undo twice: %d %+v", code, eb)
	}
	var list struct{ Proposals []store.Proposal }
	if code := e.do("GET", "/v1/proposals?status=undone", nil, &list); code != http.StatusOK || len(list.Proposals) != 1 {
		t.Errorf("undone list: %d %+v", code, list)
	}

	// A user edit after the rule's write makes undo stale.
	again := propose(t, e, c, proposals.Input{Kind: store.ProposeUpdate, TargetEntryID: tone.ID, TargetVersion: 3, Draft: d, Reason: "asked again"})
	var cur profile.Entry
	if code := e.do("PUT", "/v1/entries/"+tone.ID, map[string]any{"scope": "agent:codex", "category": "style", "key": "tone",
		"value": map[string]any{"text": "Brief, please."}, "version": 4}, &cur); code != http.StatusOK {
		t.Fatalf("user edit: %d", code)
	}
	if code := e.do("POST", "/v1/proposals/"+again.ID+"/undo", nil, &eb); code != http.StatusConflict || eb.Error.Code != "stale" {
		t.Errorf("stale undo: %d %+v", code, eb)
	}
	if code := e.do("POST", "/v1/proposals/01NOPE/undo", nil, &eb); code != http.StatusNotFound {
		t.Errorf("unknown: %d", code)
	}
}
