package proposals

import (
	"errors"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/rules"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/postgres"
	"github.com/vibed-project/StewarD/internal/store/postgres/pgtest"
)

// ruleFixture: agent "a" in workspace "kontor" with a grant that shows
// restricted entries (so updates of restricted targets reach the rule
// check), and a rule for create and update of style and preference in
// a's own scope and any workspace.
type ruleFixture struct {
	fixture
	c    identity.Caller
	rule rules.Rule
}

func baseRule() rules.Input {
	return rules.Input{AgentID: "a", Kinds: []string{"create", "update"}, Categories: []string{"style", "preference"},
		Scopes: []string{"agent", "workspace:*"}}
}

func setupRule(t *testing.T, in *rules.Input) ruleFixture { return setupRuleOn(t, openSQLite, in) }

func setupRuleOn(t *testing.T, open opener, in *rules.Input) ruleFixture {
	t.Helper()
	f := ruleFixture{fixture: setupOn(t, open)}
	f.c = f.agent(t, "a", &grants.Input{IncludeRestricted: true})
	f.c.WorkspaceID = "kontor"
	if in == nil {
		r := baseRule()
		in = &r
	}
	f.rule = f.addRule(t, *in)
	return f
}

func (f ruleFixture) addRule(t *testing.T, in rules.Input) rules.Rule {
	t.Helper()
	r, err := rules.New(in, ulid.Make().String(), "local", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if r, err = f.st.ReplaceRule(ctx, r); err != nil {
		t.Fatal(err)
	}
	return r
}

func (f ruleFixture) entryCount(t *testing.T) int {
	t.Helper()
	es, err := f.st.ListEntries(ctx, "local", store.ListOptions{IncludeDeleted: true})
	if err != nil {
		t.Fatal(err)
	}
	return len(es)
}

// openPostgres opens a schema of its own; it skips unless make test-pg
// runs it.
func openPostgres(t *testing.T) store.Store {
	t.Helper()
	st, err := postgres.Open(ctx, pgtest.Schema(t), postgres.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

var (
	own = profile.AgentScope("a")
	ws  = profile.WorkspaceScope("kontor")
)

// 11: each condition of "Applying a rule" not met leaves the proposal
// pending, and writes nothing.
func TestRuleDoesNotApply(t *testing.T) {
	restricted := func(d *store.EntryDraft) *store.EntryDraft { d.Sensitivity = profile.SensitivityRestricted; return d }
	for _, tc := range []struct {
		name string
		// prepare may change the fixture and returns the proposal input.
		prepare func(t *testing.T, f *ruleFixture) Input
	}{
		{"kind not in the rule", func(t *testing.T, f *ruleFixture) Input {
			in := baseRule()
			in.Kinds = []string{"create"}
			f.rule = f.addRule(t, in)
			e := f.entry(t, own, profile.CategoryStyle, "tone", "Brief.", profile.SensitivityNormal)
			return update(e, draft(own, profile.CategoryStyle, "tone", "Very brief."))
		}},
		{"delete", func(t *testing.T, f *ruleFixture) Input {
			e := f.entry(t, own, profile.CategoryStyle, "tone", "Brief.", profile.SensitivityNormal)
			return Input{Kind: store.ProposeDelete, TargetEntryID: e.ID, TargetVersion: 1, Reason: "gone"}
		}},
		{"category not in the rule", func(t *testing.T, f *ruleFixture) Input {
			return create(draft(own, profile.CategoryContext, "", "Works on StewarD."))
		}},
		{"boundary", func(t *testing.T, f *ruleFixture) Input {
			return create(draft(own, profile.CategoryBoundary, "", "Never push."))
		}},
		{"scope not in the rule", func(t *testing.T, f *ruleFixture) Input {
			return create(draft(profile.UserScope(), profile.CategoryStyle, "", "Brief."))
		}},
		{"restricted draft", func(t *testing.T, f *ruleFixture) Input {
			return create(restricted(draft(own, profile.CategoryStyle, "", "Brief.")))
		}},
		{"restricted target", func(t *testing.T, f *ruleFixture) Input {
			e := f.entry(t, own, profile.CategoryStyle, "tone", "Brief.", profile.SensitivityRestricted)
			return update(e, draft(own, profile.CategoryStyle, "tone", "Very brief."))
		}},
		{"target of another category", func(t *testing.T, f *ruleFixture) Input {
			e := f.entry(t, own, profile.CategoryContext, "tone", "Brief.", profile.SensitivityNormal)
			return update(e, draft(own, profile.CategoryStyle, "tone", "Very brief."))
		}},
		{"target of another scope", func(t *testing.T, f *ruleFixture) Input {
			e := f.entry(t, profile.UserScope(), profile.CategoryStyle, "tone", "Brief.", profile.SensitivityNormal)
			return update(e, draft(own, profile.CategoryStyle, "tone", "Very brief."))
		}},
		{"changed target", func(t *testing.T, f *ruleFixture) Input {
			e := f.entry(t, own, profile.CategoryStyle, "tone", "Brief.", profile.SensitivityNormal)
			in := update(e, draft(own, profile.CategoryStyle, "tone", "Very brief."))
			if _, err := f.st.UpdateEntry(ctx, "local", e.ID, 1, profile.Entry{Scope: own, Category: profile.CategoryStyle,
				Key: "tone", Value: profile.Value{Text: "Short."}, Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser}); err != nil {
				t.Fatal(err)
			}
			return in
		}},
		{"cap reached", func(t *testing.T, f *ruleFixture) Input {
			in := baseRule()
			in.DailyCap = 1
			f.rule = f.addRule(t, in)
			if p, err := f.svc.Propose(ctx, f.c, create(draft(own, profile.CategoryStyle, "", "Brief."))); err != nil || p.Status != store.ProposalApproved {
				t.Fatalf("first proposal: %+v %v", p, err)
			}
			return create(draft(own, profile.CategoryStyle, "", "Tables."))
		}},
		{"expired", func(t *testing.T, f *ruleFixture) Input {
			in := baseRule()
			exp := time.Now().Add(time.Hour)
			in.ExpiresAt = &exp
			f.rule = f.addRule(t, in)
			f.svc.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
			return create(draft(own, profile.CategoryStyle, "", "Brief."))
		}},
		{"revoked", func(t *testing.T, f *ruleFixture) Input {
			if _, err := f.st.RevokeRule(ctx, "local", f.rule.ID); err != nil {
				t.Fatal(err)
			}
			return create(draft(own, profile.CategoryStyle, "", "Brief."))
		}},
		{"another agent's rule", func(t *testing.T, f *ruleFixture) Input {
			if _, err := f.st.RevokeRule(ctx, "local", f.rule.ID); err != nil {
				t.Fatal(err)
			}
			in := baseRule()
			in.AgentID = "b"
			in.Scopes = []string{"agent", "workspace:*", "user"}
			f.rule = f.addRule(t, in)
			return create(draft(ws, profile.CategoryStyle, "", "Brief."))
		}},
	} {
		t.Run("11 "+tc.name, func(t *testing.T) {
			f := setupRule(t, nil)
			in := tc.prepare(t, &f)
			before := f.entryCount(t)
			p, err := f.svc.Propose(ctx, f.c, in)
			if err != nil {
				t.Fatalf("propose: %v", err)
			}
			if p.Status != store.ProposalPending || p.DecidedBy != "" || p.ResultEntryID != "" {
				t.Errorf("proposal = %+v, want pending and undecided", p)
			}
			if n := f.entryCount(t); n != before {
				t.Errorf("%d entries after the proposal, want %d", n, before)
			}
		})
	}
}

// 12: a matching proposal is approved in the same transaction by the
// rule; 10: still no access events.
func TestRuleApproves(t *testing.T) { testRuleApproves(t, openSQLite) }

func TestRuleApprovesPostgres(t *testing.T) { testRuleApproves(t, openPostgres) }

func testRuleApproves(t *testing.T, open opener) {
	f := setupRuleOn(t, open, nil)
	target := f.entry(t, ws, profile.CategoryPreference, "pm", "npm", profile.SensitivityNormal)
	evsBefore, _ := f.st.ListEvents(ctx, "local", store.LedgerFilter{})

	p, err := f.svc.Propose(ctx, f.c, create(draft(own, profile.CategoryStyle, "format", "Prefers tables.")))
	if err != nil || p.Status != store.ProposalApproved || p.DecidedBy != f.rule.DecidedBy() || p.DecidedAt == nil || p.ResultVersion != 1 {
		t.Fatalf("create: %+v %v", p, err)
	}
	e, err := f.st.GetEntry(ctx, "local", p.ResultEntryID)
	if err != nil || e.Value.Text != "Prefers tables." || e.Source != "agent_proposal:a" || e.Scope != own {
		t.Fatalf("created entry: %+v %v", e, err)
	}

	// The draft's omitted sensitivity is the target's (normal).
	d := draft(ws, profile.CategoryPreference, "pm", "pnpm")
	d.Sensitivity = ""
	p, err = f.svc.Propose(ctx, f.c, update(target, d))
	if err != nil || p.Status != store.ProposalApproved || p.ResultEntryID != target.ID || p.ResultVersion != 2 {
		t.Fatalf("update: %+v %v", p, err)
	}
	if e, _ := f.st.GetEntry(ctx, "local", target.ID); e.Version != 2 || e.Value.Text != "pnpm" || e.Source != "agent_proposal:a" {
		t.Fatalf("updated entry: %+v", e)
	}
	stored, err := f.svc.Get(ctx, p.ID)
	if err != nil || stored.Proposal.Status != store.ProposalApproved || stored.Proposal.DecidedBy != f.rule.DecidedBy() {
		t.Fatalf("stored proposal: %+v %v", stored.Proposal, err)
	}
	if evs, _ := f.st.ListEvents(ctx, "local", store.LedgerFilter{}); len(evs) != len(evsBefore) {
		t.Errorf("rule approvals appended %d access events", len(evs)-len(evsBefore))
	}
	// An approved proposal is decided: the user cannot approve it again.
	if _, _, err := f.svc.Approve(ctx, p.ID, nil, false); !errors.Is(err, store.ErrInvalidState) {
		t.Errorf("approve a rule-approved proposal: %v", err)
	}
}

// The cap counts approvals in the 24 hours before now.
func TestRuleCapWindow(t *testing.T) {
	in := baseRule()
	in.DailyCap = 2
	f := setupRule(t, &in)
	for i, want := range []store.ProposalStatus{store.ProposalApproved, store.ProposalApproved, store.ProposalPending} {
		p, err := f.svc.Propose(ctx, f.c, create(draft(own, profile.CategoryStyle, "", string(rune('a'+i)))))
		if err != nil || p.Status != want {
			t.Fatalf("proposal %d: %+v %v, want %s", i, p, err, want)
		}
	}
	f.svc.Now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	if p, err := f.svc.Propose(ctx, f.c, create(draft(own, profile.CategoryStyle, "", "d"))); err != nil || p.Status != store.ProposalApproved {
		t.Fatalf("a day later: %+v %v", p, err)
	}
}

// 13: a matching proposal whose write fails stays pending, and nothing is
// written. In Postgres the failed statement would abort the transaction
// without the savepoint.
func TestRuleWriteFailsStaysPending(t *testing.T) { testRuleWriteFailsStaysPending(t, openSQLite) }

func TestRuleWriteFailsStaysPendingPostgres(t *testing.T) {
	testRuleWriteFailsStaysPending(t, openPostgres)
}

func testRuleWriteFailsStaysPending(t *testing.T, open opener) {
	f := setupRuleOn(t, open, nil)
	f.entry(t, own, profile.CategoryStyle, "tone", "Brief.", profile.SensitivityNormal)
	before := f.entryCount(t)
	p, err := f.svc.Propose(ctx, f.c, create(draft(own, profile.CategoryStyle, "tone", "Long.")))
	if err != nil || p.Status != store.ProposalPending || p.DecidedBy != "" {
		t.Fatalf("duplicate merge key: %+v %v", p, err)
	}
	if n := f.entryCount(t); n != before {
		t.Errorf("%d entries, want %d", n, before)
	}
	if ps, _ := f.svc.List(ctx, store.ProposalFilter{Status: store.ProposalPending}); len(ps) != 1 || ps[0].ID != p.ID {
		t.Errorf("pending = %+v", ps)
	}
	// The user can still decide it.
	if _, err := f.svc.Reject(ctx, p.ID); err != nil {
		t.Errorf("reject: %v", err)
	}
}

// 14: a new rule replaces the agent's previous one; a revoked key or
// grant refuses the proposal before any rule is read.
func TestRuleReplacedAndRevocations(t *testing.T) {
	f := setupRule(t, nil)
	in := baseRule()
	in.Categories = []string{"preference"}
	f.rule = f.addRule(t, in)
	if p, err := f.svc.Propose(ctx, f.c, create(draft(own, profile.CategoryStyle, "", "Brief."))); err != nil || p.Status != store.ProposalPending {
		t.Errorf("style after the rule was replaced: %+v %v", p, err)
	}
	if p, err := f.svc.Propose(ctx, f.c, create(draft(own, profile.CategoryPreference, "", "Go."))); err != nil || p.Status != store.ProposalApproved {
		t.Errorf("preference under the new rule: %+v %v", p, err)
	}

	g, err := f.st.CurrentGrant(ctx, "local", "a")
	if err != nil || g == nil {
		t.Fatal(g, err)
	}
	if _, err := f.st.RevokeGrant(ctx, "local", g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Propose(ctx, f.c, create(draft(own, profile.CategoryPreference, "", "Rust."))); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("revoked grant: %v", err)
	}

	f2 := setupRule(t, nil)
	keys, err := f2.st.ListKeys(ctx, "local", "a")
	if err != nil || len(keys) != 1 {
		t.Fatal(keys, err)
	}
	if _, err := f2.st.RevokeKey(ctx, "local", keys[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f2.svc.Propose(ctx, f2.c, create(draft(own, profile.CategoryPreference, "", "Rust."))); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("revoked key: %v", err)
	}
	for _, fx := range []ruleFixture{f, f2} {
		if ps, _ := fx.svc.List(ctx, store.ProposalFilter{}); len(ps) > 2 {
			t.Errorf("refused proposals were stored: %+v", ps)
		}
	}
}

// 15: undo of an update restores the previous content as a new version;
// undo of a create deletes the entry; undo after a user edit is stale;
// undo of a user-approved proposal is invalid_state.
func TestUndo(t *testing.T) { testUndo(t, openSQLite) }

func TestUndoPostgres(t *testing.T) { testUndo(t, openPostgres) }

func testUndo(t *testing.T, open opener) {
	f := setupRuleOn(t, open, nil)
	target := f.entry(t, own, profile.CategoryStyle, "tone", "Brief.", profile.SensitivityNormal)

	pu, err := f.svc.Propose(ctx, f.c, update(target, draft(own, profile.CategoryStyle, "tone", "Very brief.")))
	if err != nil || pu.Status != store.ProposalApproved {
		t.Fatalf("update: %+v %v", pu, err)
	}
	p, e, err := f.svc.Undo(ctx, pu.ID)
	if err != nil || p.Status != store.ProposalUndone || p.DecidedBy != f.rule.DecidedBy() || p.DecidedAt == nil ||
		p.ResultEntryID != target.ID || p.ResultVersion != 2 {
		t.Fatalf("undo update: %+v %v", p, err)
	}
	if e.Version != 3 || e.Value.Text != "Brief." || e.Source != profile.SourceUser || e.Deleted() {
		t.Errorf("restored entry = %+v", e)
	}
	if _, _, err := f.svc.Undo(ctx, pu.ID); !errors.Is(err, store.ErrInvalidState) {
		t.Errorf("undo twice: %v", err)
	}
	// An undone approval still counts toward the cap.
	if u, err := f.st.RuleUsage(ctx, "local", f.rule.ID, time.Now().Add(-time.Hour)); err != nil || u.Approved != 1 {
		t.Errorf("usage after undo = %+v %v", u, err)
	}

	pc, err := f.svc.Propose(ctx, f.c, create(draft(own, profile.CategoryPreference, "pm", "pnpm")))
	if err != nil || pc.Status != store.ProposalApproved {
		t.Fatalf("create: %+v %v", pc, err)
	}
	if _, e, err := f.svc.Undo(ctx, pc.ID); err != nil || !e.Deleted() || e.ID != pc.ResultEntryID {
		t.Errorf("undo create: %+v %v", e, err)
	}

	// After the user changed the entry, nothing is undone.
	pe, err := f.svc.Propose(ctx, f.c, create(draft(own, profile.CategoryPreference, "lang", "Go")))
	if err != nil || pe.Status != store.ProposalApproved {
		t.Fatalf("create: %+v %v", pe, err)
	}
	if _, err := f.st.UpdateEntry(ctx, "local", pe.ResultEntryID, 1, profile.Entry{Scope: own, Category: profile.CategoryPreference,
		Key: "lang", Value: profile.Value{Text: "Go and Rust"}, Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.Undo(ctx, pe.ID); !errors.Is(err, ErrStale) {
		t.Errorf("undo after a user edit: %v", err)
	}
	if got, _ := f.st.GetProposal(ctx, "local", pe.ID); got.Status != store.ProposalApproved {
		t.Errorf("stale undo changed the proposal: %+v", got)
	}

	// A proposal the user approved, and a pending one, cannot be undone.
	pp, err := f.svc.Propose(ctx, f.c, create(draft(profile.UserScope(), profile.CategoryStyle, "", "Tables.")))
	if err != nil || pp.Status != store.ProposalPending {
		t.Fatalf("pending: %+v %v", pp, err)
	}
	if _, _, err := f.svc.Undo(ctx, pp.ID); !errors.Is(err, store.ErrInvalidState) {
		t.Errorf("undo pending: %v", err)
	}
	if _, _, err := f.svc.Approve(ctx, pp.ID, nil, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.Undo(ctx, pp.ID); !errors.Is(err, store.ErrInvalidState) {
		t.Errorf("undo a user approval: %v", err)
	}
}
