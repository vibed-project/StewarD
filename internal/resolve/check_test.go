package resolve

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
)

func (f fixture) typed(t *testing.T, s profile.Scope, c profile.Category, text, schema, data string) profile.Entry {
	t.Helper()
	v := profile.Value{Text: text}
	if data != "" {
		v.Data = json.RawMessage(data)
	}
	e, err := f.st.CreateEntry(ctx, "local", profile.Entry{Scope: s, Category: c, Value: v,
		Schema: json.RawMessage(schema), Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

const checklist = `{"template":"checklist"}`
const checklistData = `{"items":[{"id":"tests","text":"Tests pass"},{"id":"docs","text":"Docs updated"}]}`

func TestCheckOutcome(t *testing.T) {
	f := setup(t)
	dod := f.typed(t, profile.UserScope(), profile.CategoryExpectation, "Tests pass and docs are updated.", checklist, checklistData)
	limit := f.typed(t, profile.UserScope(), profile.CategoryExpectation, "PRs stay under 400 lines.",
		`{"template":"numeric_limit"}`, `{"metric":"pr.changed_lines","unit":"lines","bound":"max","value":400}`)
	custom := f.typed(t, profile.UserScope(), profile.CategoryExpectation, "Report has a summary.",
		`{"json_schema":{"type":"object","required":["summary"]}}`, "")
	free := f.add(t, profile.UserScope(), profile.CategoryExpectation, "", "Be thorough.", profile.SensitivityNormal)
	boundary := f.typed(t, profile.UserScope(), profile.CategoryBoundary, "No pushes to main.",
		`{"template":"forbidden_actions"}`, `{"actions":["git.push:main"]}`)
	c := with(f.approve(t, "claude-code"), "", "Claude Code", "S1")

	for _, tc := range []struct {
		name    string
		id      string
		result  string
		outcome string
		errs    []string
	}{
		{"checklist pass", dod.ID, `{"done":["tests","docs"]}`, "pass", nil},
		{"checklist fail", dod.ID, `{"done":["tests"]}`, "fail", []string{`missing item "docs" (Docs updated)`}},
		{"numeric fail", limit.ID, `{"value":412}`, "fail", []string{"412 lines is above the maximum of 400"}},
		{"numeric pass", limit.ID, `{"value":12}`, "pass", nil},
		{"custom pass", custom.ID, `{"summary":"ok"}`, "pass", nil},
		{"custom fail", custom.ID, `{}`, "fail", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(f.events(t))
			r, err := f.svc.CheckOutcome(ctx, c, tc.id, json.RawMessage(tc.result))
			if err != nil {
				t.Fatal(err)
			}
			if r.Outcome != tc.outcome || r.ErrorCount == nil || (tc.outcome == "pass") != (*r.ErrorCount == 0) {
				t.Fatalf("result = %+v", r)
			}
			if tc.errs != nil && strings.Join(r.Errors, "|") != strings.Join(tc.errs, "|") {
				t.Errorf("errors = %q, want %q", r.Errors, tc.errs)
			}
			if tc.outcome == "fail" && len(r.Errors) == 0 {
				t.Error("fail without errors")
			}
			evs := f.events(t)
			if len(evs) != before+1 {
				t.Fatalf("events %d -> %d", before, len(evs))
			}
			ev := evs[len(evs)-1]
			if ev.ID != r.AccessEventID || ev.Kind != ledger.KindCheck || string(ev.Outcome) != tc.outcome ||
				*ev.ErrorCount != *r.ErrorCount || ev.Decision != "" || ev.Purpose != PurposeCheck ||
				len(ev.Entries) != 1 || ev.Entries[0] != *r.Expectation || ev.Entries[0].ID != tc.id ||
				ev.GrantID == nil || ev.KeyID == "" || !ev.IdentityVerified || ev.Client != "Claude Code" || ev.SessionID != "S1" {
				t.Errorf("event = %+v", ev)
			}
			// The result body is never stored.
			if b, _ := json.Marshal(ev); strings.Contains(string(b), tc.result) {
				t.Errorf("event contains the result: %s", b)
			}
		})
	}

	// Not checkable: free text and boundaries; nothing recorded.
	before := len(f.events(t))
	for _, id := range []string{free.ID, boundary.ID} {
		r, err := f.svc.CheckOutcome(ctx, c, id, json.RawMessage(`{}`))
		if err != nil || r.Outcome != OutcomeNotCheckable || r.AccessEventID != "" || r.ErrorCount != nil {
			t.Errorf("%s: %+v %v", id, r, err)
		}
	}
	if n := len(f.events(t)); n != before {
		t.Errorf("not_checkable recorded %d events", n-before)
	}

	// The chain still verifies with check records in it.
	evs := f.events(t)
	if res := ledger.Verify(evs, nil); !res.OK {
		t.Errorf("verify = %+v", res)
	}
}

func TestCheckOutcomeRefusalsRecordNothing(t *testing.T) {
	f := setup(t)
	dod := f.typed(t, profile.UserScope(), profile.CategoryExpectation, "Done.", checklist, checklistData)
	otherAgents := f.typed(t, profile.AgentScope("codex"), profile.CategoryExpectation, "Done.", checklist, checklistData)
	otherWS := f.typed(t, profile.WorkspaceScope("kontor"), profile.CategoryExpectation, "Done.", checklist, checklistData)
	restricted, err := f.st.CreateEntry(ctx, "local", profile.Entry{Scope: profile.UserScope(), Category: profile.CategoryExpectation,
		Value: profile.Value{Text: "Secret.", Data: json.RawMessage(checklistData)}, Schema: json.RawMessage(checklist),
		Sensitivity: profile.SensitivityRestricted, Source: profile.SourceUser})
	if err != nil {
		t.Fatal(err)
	}
	deleted := f.typed(t, profile.UserScope(), profile.CategoryExpectation, "Old.", checklist, checklistData)
	if _, err := f.st.DeleteEntry(ctx, "local", deleted.ID, deleted.Version); err != nil {
		t.Fatal(err)
	}

	approved := with(f.approve(t, "claude-code"), "other-ws", "", "")
	pending, _ := f.registerPending(t, "newbie")
	noGrantKey, _, _ := identity.IssueKey(ctx, f.st, "local", "nogrant", "")
	styleOnlyKey, _, _ := identity.IssueKey(ctx, f.st, "local", "styleonly", "")
	g, err := grants.New(grants.Input{Categories: []string{"style"}}, ulid.Make().String(), "local", "styleonly", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.ReplaceGrant(ctx, g); err != nil {
		t.Fatal(err)
	}
	good := json.RawMessage(`{"done":["tests","docs"]}`)

	for _, tc := range []struct {
		name   string
		caller identity.Caller
		id     string
		result json.RawMessage
		want   error
	}{
		{"no key", identity.Caller{AgentID: "x"}, dod.ID, good, ErrNotAllowed},
		{"pending key", pending, dod.ID, good, ErrNotAllowed},
		{"no grant", identity.Caller{AgentID: "nogrant", Key: noGrantKey}, dod.ID, good, ErrNotAllowed},
		{"category not granted", identity.Caller{AgentID: "styleonly", Key: styleOnlyKey}, dod.ID, good, ErrNotAllowed},
		{"unknown id", approved, "01NOPE", good, ErrNotAllowed},
		{"other agent's entry", approved, otherAgents.ID, good, ErrNotAllowed},
		{"other workspace", approved, otherWS.ID, good, ErrNotAllowed},
		{"restricted", approved, restricted.ID, good, ErrNotAllowed},
		{"deleted", approved, deleted.ID, good, ErrNotAllowed},
		{"empty id", approved, "", good, ErrInvalidRequest},
		{"not JSON", approved, dod.ID, json.RawMessage(`{`), ErrInvalidRequest},
		{"wrong shape", approved, dod.ID, json.RawMessage(`{"done":"tests"}`), ErrInvalidRequest},
		{"too large", approved, dod.ID, json.RawMessage(`"` + strings.Repeat("x", 70<<10) + `"`), ErrInvalidRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := f.svc.CheckOutcome(ctx, tc.caller, tc.id, tc.result)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			// A refusal reveals nothing about the entry.
			if strings.Contains(err.Error(), "Done.") || strings.Contains(err.Error(), "Secret.") {
				t.Errorf("error leaks content: %v", err)
			}
		})
	}
	if evs := f.events(t); len(evs) != 0 {
		t.Errorf("refusals recorded %d events: %+v", len(evs), evs)
	}

	// The same agent in the right workspace may check the workspace entry.
	in := with(approved, "kontor", "", "")
	if r, err := f.svc.CheckOutcome(ctx, in, otherWS.ID, good); err != nil || r.Outcome != "pass" {
		t.Errorf("workspace check = %+v %v", r, err)
	}
}
