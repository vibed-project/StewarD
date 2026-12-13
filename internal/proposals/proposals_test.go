package proposals

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

var ctx = context.Background()

type fixture struct {
	st  store.Store
	svc *Service
}

// opener opens an empty store for one test.
type opener func(t *testing.T) store.Store

func openSQLite(t *testing.T) store.Store {
	t.Helper()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "steward.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func setup(t *testing.T) fixture { return setupOn(t, openSQLite) }

func setupOn(t *testing.T, open opener) fixture {
	t.Helper()
	st := open(t)
	return fixture{st: st, svc: New(st, "local")}
}

// agent issues an approved key with the given grant (nil: default).
func (f fixture) agent(t *testing.T, id string, in *grants.Input) identity.Caller {
	t.Helper()
	key, _, err := identity.IssueKey(ctx, f.st, "local", id, "")
	if err != nil {
		t.Fatal(err)
	}
	g := grants.Default(ulid.Make().String(), "local", id, time.Now())
	if in != nil {
		if g, err = grants.New(*in, ulid.Make().String(), "local", id, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.st.ReplaceGrant(ctx, g); err != nil {
		t.Fatal(err)
	}
	return identity.Caller{AgentID: id, Key: key}
}

func (f fixture) entry(t *testing.T, s profile.Scope, c profile.Category, key, text string, sens profile.Sensitivity) profile.Entry {
	t.Helper()
	e, err := f.st.CreateEntry(ctx, "local", profile.Entry{Scope: s, Category: c, Key: key, Value: profile.Value{Text: text},
		Sensitivity: sens, Source: profile.SourceUser})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func draft(s profile.Scope, c profile.Category, key, text string) *store.EntryDraft {
	return &store.EntryDraft{Scope: s, Category: c, Key: key, Value: profile.Value{Text: text}, Sensitivity: profile.SensitivityNormal}
}

func create(d *store.EntryDraft) Input {
	return Input{Kind: store.ProposeCreate, Draft: d, Reason: "seen twice"}
}

func update(e profile.Entry, d *store.EntryDraft) Input {
	return Input{Kind: store.ProposeUpdate, TargetEntryID: e.ID, TargetVersion: e.Version, Draft: d, Reason: "out of date"}
}

// Cases follow the test matrix in spec/proposals.md.
func TestWhoMayPropose(t *testing.T) {
	f := setup(t)
	approved := f.agent(t, "claude-code", nil)
	pendingKey, _ := identity.MintKey()
	identity.RegisterStdioKey(ctx, f.st, "local", "newbie", pendingKey, "")
	noGrantKey, _, _ := identity.IssueKey(ctx, f.st, "local", "nogrant", "")
	in := create(draft(profile.UserScope(), profile.CategoryStyle, "tone", "Casual."))

	for _, tc := range []struct {
		name   string
		caller identity.Caller
	}{
		{"no key", identity.Caller{AgentID: "x"}},
		{"pending key", identity.Caller{AgentID: "newbie", Key: pendingKey}},
		{"approved key without grant", identity.Caller{AgentID: "nogrant", Key: noGrantKey}},
		{"someone else's key", identity.Caller{AgentID: "impostor", Key: approved.Key}},
	} {
		t.Run("1 "+tc.name, func(t *testing.T) {
			if _, err := f.svc.Propose(ctx, tc.caller, in); !errors.Is(err, ErrNotAllowed) {
				t.Errorf("err = %v, want ErrNotAllowed", err)
			}
		})
	}
	if ps, _ := f.svc.List(ctx, store.ProposalFilter{}); len(ps) != 0 {
		t.Errorf("refusals stored proposals: %+v", ps)
	}
	if p, err := f.svc.Propose(ctx, approved, in); err != nil || p.Status != store.ProposalPending || p.AgentID != "claude-code" {
		t.Fatalf("approved agent: %+v %v", p, err)
	}
}

func TestCreateScopes(t *testing.T) {
	f := setup(t)
	c := f.agent(t, "claude-code", nil)
	c.WorkspaceID = "kontor"
	for _, tc := range []struct {
		scope profile.Scope
		ok    bool
	}{
		{profile.UserScope(), true},
		{profile.AgentScope("claude-code"), true},
		{profile.WorkspaceScope("kontor"), true},
		{profile.AgentScope("codex"), false},
		{profile.WorkspaceScope("other"), false},
		{profile.OrgScope(), false},
	} {
		t.Run("2 "+tc.scope.String(), func(t *testing.T) {
			_, err := f.svc.Propose(ctx, c, create(draft(tc.scope, profile.CategoryStyle, "", "x")))
			if tc.ok != (err == nil) || (!tc.ok && !errors.Is(err, ErrNotAllowed)) {
				t.Errorf("err = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestTargetsMustBeVisible(t *testing.T) {
	f := setup(t)
	c := f.agent(t, "claude-code", &grants.Input{Categories: []string{"style"}, Scopes: []string{"user", "agent"}})
	visible := f.entry(t, profile.UserScope(), profile.CategoryStyle, "tone", "Brief.", profile.SensitivityNormal)
	hidden := map[string]profile.Entry{
		"ungranted category":  f.entry(t, profile.UserScope(), profile.CategoryContext, "", "Berlin", profile.SensitivityNormal),
		"other agent's entry": f.entry(t, profile.AgentScope("codex"), profile.CategoryStyle, "", "x", profile.SensitivityNormal),
		"restricted":          f.entry(t, profile.UserScope(), profile.CategoryStyle, "secret", "x", profile.SensitivityRestricted),
		"ungranted workspace": f.entry(t, profile.WorkspaceScope("kontor"), profile.CategoryStyle, "", "x", profile.SensitivityNormal),
	}
	for name, e := range hidden {
		t.Run("3 "+name, func(t *testing.T) {
			_, err := f.svc.Propose(ctx, c, update(e, draft(e.Scope, e.Category, e.Key, "changed")))
			if !errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), "that you can see") || strings.Contains(err.Error(), e.Value.Text) {
				t.Errorf("err = %v", err)
			}
		})
	}
	if _, err := f.svc.Propose(ctx, c, Input{Kind: store.ProposeDelete, TargetEntryID: "nope", TargetVersion: 1, Reason: "r"}); !errors.Is(err, ErrNotAllowed) ||
		!strings.Contains(err.Error(), "that you can see") {
		t.Errorf("missing target: %v", err)
	}
	// A visible entry may be updated and deleted, but not moved to another agent's scope.
	if _, err := f.svc.Propose(ctx, c, update(visible, draft(profile.UserScope(), profile.CategoryStyle, "tone", "Very brief."))); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Propose(ctx, c, update(visible, draft(profile.AgentScope("codex"), profile.CategoryStyle, "tone", "x"))); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("move to another agent: %v", err)
	}
	if _, err := f.svc.Propose(ctx, c, Input{Kind: store.ProposeUpdate, TargetEntryID: visible.ID, TargetVersion: 9,
		Draft: draft(profile.UserScope(), profile.CategoryStyle, "tone", "x"), Reason: "r"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("future version: %v", err)
	}
}

// An omitted sensitivity defaults like a REST write for a new entry and
// keeps the target's own for an update, so it never lowers it.
func TestOmittedSensitivity(t *testing.T) {
	f := setup(t)
	c := f.agent(t, "claude-code", &grants.Input{Categories: []string{"style"}, Scopes: []string{"user", "agent"}, IncludeRestricted: true})
	bare := func(key, text string) *store.EntryDraft {
		return &store.EntryDraft{Scope: profile.UserScope(), Category: profile.CategoryStyle, Key: key, Value: profile.Value{Text: text}}
	}

	d := bare("tone", "Brief.")
	p, err := f.svc.Propose(ctx, c, create(d))
	if err != nil {
		t.Fatalf("create without sensitivity: %v", err)
	}
	if p.Draft.Sensitivity != profile.SensitivityNormal {
		t.Errorf("create: sensitivity = %q, want normal", p.Draft.Sensitivity)
	}
	if d.Sensitivity != "" {
		t.Errorf("the caller's draft was changed: %q", d.Sensitivity)
	}

	secret := f.entry(t, profile.UserScope(), profile.CategoryStyle, "secret", "x", profile.SensitivityRestricted)
	p, err = f.svc.Propose(ctx, c, update(secret, bare("secret", "y")))
	if err != nil {
		t.Fatalf("update without sensitivity: %v", err)
	}
	if p.Draft.Sensitivity != profile.SensitivityRestricted {
		t.Errorf("update: sensitivity = %q, want the target's restricted", p.Draft.Sensitivity)
	}

	pub := bare("lang", "German")
	pub.Sensitivity = profile.SensitivityPublic
	if p, err = f.svc.Propose(ctx, c, create(pub)); err != nil || p.Draft.Sensitivity != profile.SensitivityPublic {
		t.Errorf("explicit sensitivity: %+v %v", p.Draft, err)
	}
	bad := bare("x", "y")
	bad.Sensitivity = "secret"
	if _, err := f.svc.Propose(ctx, c, create(bad)); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown sensitivity: %v", err)
	}
}

func TestInvalidInput(t *testing.T) {
	f := setup(t)
	c := f.agent(t, "a", nil)
	typed := draft(profile.UserScope(), profile.CategoryBoundary, "git", "No pushes.")
	typed.Schema = []byte(`{"template":"forbidden_actions"}`)
	typed.Value.Data = []byte(`{"actions":[]}`)
	for name, in := range map[string]Input{
		"4 invalid typed draft":  create(typed),
		"blank reason":           {Kind: store.ProposeCreate, Draft: draft(profile.UserScope(), profile.CategoryStyle, "", "x"), Reason: " "},
		"long reason":            {Kind: store.ProposeCreate, Draft: draft(profile.UserScope(), profile.CategoryStyle, "", "x"), Reason: strings.Repeat("r", 513)},
		"unknown kind":           {Kind: "merge", Reason: "r"},
		"create with target":     {Kind: store.ProposeCreate, TargetEntryID: "E", TargetVersion: 1, Draft: draft(profile.UserScope(), profile.CategoryStyle, "", "x"), Reason: "r"},
		"update without target":  {Kind: store.ProposeUpdate, Draft: draft(profile.UserScope(), profile.CategoryStyle, "", "x"), Reason: "r"},
		"delete with a draft":    {Kind: store.ProposeDelete, TargetEntryID: "E", TargetVersion: 1, Draft: draft(profile.UserScope(), profile.CategoryStyle, "", "x"), Reason: "r"},
		"create without a draft": {Kind: store.ProposeCreate, Reason: "r"},
		"empty text":             create(draft(profile.UserScope(), profile.CategoryStyle, "", "")),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := f.svc.Propose(ctx, c, in); !errors.Is(err, ErrInvalid) {
				t.Errorf("err = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestPendingLimit(t *testing.T) {
	f := setup(t)
	c := f.agent(t, "a", nil)
	target := f.entry(t, profile.UserScope(), profile.CategoryStyle, "tone", "x", profile.SensitivityNormal)
	if _, err := f.svc.Propose(ctx, c, update(target, draft(profile.UserScope(), profile.CategoryStyle, "tone", "y"))); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < MaxPendingPerAgent; i++ {
		if _, err := f.svc.Propose(ctx, c, create(draft(profile.UserScope(), profile.CategoryStyle, "", fmt.Sprint(i)))); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := f.svc.Propose(ctx, c, create(draft(profile.UserScope(), profile.CategoryStyle, "", "one more"))); !errors.Is(err, ErrTooMany) {
		t.Errorf("21st: %v", err)
	}
	// Superseding an existing pending proposal does not count against the limit.
	if _, err := f.svc.Propose(ctx, c, update(target, draft(profile.UserScope(), profile.CategoryStyle, "tone", "z"))); err != nil {
		t.Errorf("supersede at the limit: %v", err)
	}
	if n, _ := f.st.CountPending(ctx, "local", "a"); n != MaxPendingPerAgent {
		t.Errorf("pending = %d", n)
	}
}

func TestApprove(t *testing.T) {
	f := setup(t)
	c := f.agent(t, "claude-code", nil)
	target := f.entry(t, profile.UserScope(), profile.CategoryStyle, "tone", "Brief.", profile.SensitivityNormal)
	gone := f.entry(t, profile.UserScope(), profile.CategoryContext, "tz", "UTC", profile.SensitivityNormal)

	pc, _ := f.svc.Propose(ctx, c, create(draft(profile.UserScope(), profile.CategoryPreference, "lang", "Prefers Go.")))
	pu, _ := f.svc.Propose(ctx, c, update(target, draft(profile.UserScope(), profile.CategoryStyle, "tone", "Very brief.")))
	pd, _ := f.svc.Propose(ctx, c, Input{Kind: store.ProposeDelete, TargetEntryID: gone.ID, TargetVersion: 1, Reason: "you moved"})
	evsBefore, _ := f.st.ListEvents(ctx, "local", store.LedgerFilter{})

	// 6: create, update and delete.
	p, e, err := f.svc.Approve(ctx, pc.ID, nil, false)
	if err != nil || e.Version != 1 || e.Source != "agent_proposal:claude-code" || p.Status != store.ProposalApproved || p.ResultEntryID != e.ID || p.ResultVersion != 1 {
		t.Fatalf("approve create: %+v %+v %v", p, e, err)
	}
	// 7: with the user's edit.
	p, e, err = f.svc.Approve(ctx, pu.ID, draft(profile.UserScope(), profile.CategoryStyle, "tone", "Brief, but complete."), false)
	if err != nil || e.ID != target.ID || e.Version != 2 || e.Value.Text != "Brief, but complete." || e.Source != "agent_proposal:claude-code" || p.ResultVersion != 2 {
		t.Fatalf("approve update: %+v %+v %v", p, e, err)
	}
	p, e, err = f.svc.Approve(ctx, pd.ID, nil, false)
	if err != nil || !e.Deleted() || p.ResultVersion != 2 {
		t.Fatalf("approve delete: %+v %+v %v", p, e, err)
	}
	// 9: deciding twice.
	if _, _, err := f.svc.Approve(ctx, pc.ID, nil, false); !errors.Is(err, store.ErrInvalidState) {
		t.Errorf("approve twice: %v", err)
	}
	if _, err := f.svc.Reject(ctx, pc.ID); !errors.Is(err, store.ErrInvalidState) {
		t.Errorf("reject approved: %v", err)
	}
	// 10: proposals and approvals never append access events.
	if evs, _ := f.st.ListEvents(ctx, "local", store.LedgerFilter{}); len(evs) != len(evsBefore) {
		t.Errorf("ledger grew from %d to %d", len(evsBefore), len(evs))
	}
	// The user editing the entry afterwards makes it theirs again.
	cur, _ := f.st.GetEntry(ctx, "local", target.ID)
	mine, _ := f.st.UpdateEntry(ctx, "local", target.ID, cur.Version, profile.Entry{Scope: profile.UserScope(), Category: profile.CategoryStyle,
		Key: "tone", Value: profile.Value{Text: "Mine."}, Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser})
	if mine.Source != profile.SourceUser {
		t.Errorf("user edit source = %s", mine.Source)
	}
}

func TestStaleAndRebase(t *testing.T) {
	f := setup(t)
	c := f.agent(t, "a", nil)
	target := f.entry(t, profile.UserScope(), profile.CategoryStyle, "tone", "v1", profile.SensitivityNormal)
	p, _ := f.svc.Propose(ctx, c, update(target, draft(profile.UserScope(), profile.CategoryStyle, "tone", "agent v")))
	// The user changes the entry meanwhile.
	f.st.UpdateEntry(ctx, "local", target.ID, 1, profile.Entry{Scope: profile.UserScope(), Category: profile.CategoryStyle,
		Key: "tone", Value: profile.Value{Text: "user v2"}, Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser})

	got, _, err := f.svc.Approve(ctx, p.ID, nil, false)
	if !errors.Is(err, ErrStale) || got.Status != store.ProposalStale {
		t.Fatalf("8 stale: %+v %v", got, err)
	}
	if cur, _ := f.st.GetEntry(ctx, "local", target.ID); cur.Value.Text != "user v2" {
		t.Fatalf("stale approval wrote: %+v", cur)
	}
	d, err := f.svc.Get(ctx, p.ID)
	if err != nil || d.Base == nil || d.Base.Value.Text != "v1" || d.Current == nil || d.Current.Value.Text != "user v2" {
		t.Fatalf("detail = %+v %v", d, err)
	}
	// Approving again without rebase stays stale.
	if _, _, err := f.svc.Approve(ctx, p.ID, nil, false); !errors.Is(err, ErrStale) {
		t.Errorf("second plain approve: %v", err)
	}
	got, e, err := f.svc.Approve(ctx, p.ID, nil, true)
	if err != nil || e.Version != 3 || e.Value.Text != "agent v" || got.Status != store.ProposalApproved {
		t.Fatalf("rebase: %+v %+v %v", got, e, err)
	}
}

func TestRejectWritesNothing(t *testing.T) {
	f := setup(t)
	c := f.agent(t, "a", nil)
	p, _ := f.svc.Propose(ctx, c, create(draft(profile.UserScope(), profile.CategoryStyle, "", "x")))
	r, err := f.svc.Reject(ctx, p.ID)
	if err != nil || r.Status != store.ProposalRejected {
		t.Fatalf("reject: %+v %v", r, err)
	}
	if es, _ := f.st.ListEntries(ctx, "local", store.ListOptions{}); len(es) != 0 {
		t.Errorf("reject wrote entries: %+v", es)
	}
	if _, _, err := f.svc.Approve(ctx, p.ID, nil, false); !errors.Is(err, store.ErrInvalidState) {
		t.Errorf("approve rejected: %v", err)
	}
}

func TestApproveEditRules(t *testing.T) {
	f := setup(t)
	c := f.agent(t, "a", nil)
	target := f.entry(t, profile.UserScope(), profile.CategoryStyle, "tone", "x", profile.SensitivityNormal)
	pc, _ := f.svc.Propose(ctx, c, create(draft(profile.UserScope(), profile.CategoryStyle, "", "x")))
	if _, _, err := f.svc.Approve(ctx, pc.ID, draft(profile.OrgScope(), profile.CategoryStyle, "", "x"), false); !errors.Is(err, ErrInvalid) {
		t.Errorf("edit into org scope: %v", err)
	}
	if _, _, err := f.svc.Approve(ctx, pc.ID, draft(profile.UserScope(), profile.CategoryStyle, "", ""), false); !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("invalid edit: %v", err)
	}
	pd, _ := f.svc.Propose(ctx, c, Input{Kind: store.ProposeDelete, TargetEntryID: target.ID, TargetVersion: 1, Reason: "r"})
	if _, _, err := f.svc.Approve(ctx, pd.ID, draft(profile.UserScope(), profile.CategoryStyle, "", "x"), false); !errors.Is(err, ErrInvalid) {
		t.Errorf("edit a delete: %v", err)
	}
	if p, _ := f.st.GetProposal(ctx, "local", pc.ID); p.Status != store.ProposalPending {
		t.Errorf("failed approvals changed the proposal: %s", p.Status)
	}
}

// workspace:* in the grant still only reaches the caller's current
// workspace, as in resolve.
func TestOtherWorkspaceNotVisible(t *testing.T) {
	f := setup(t)
	c := f.agent(t, "a", nil) // default grant includes workspace:*
	other := f.entry(t, profile.WorkspaceScope("other"), profile.CategoryStyle, "", "x", profile.SensitivityNormal)
	for _, ws := range []string{"", "kontor"} {
		c.WorkspaceID = ws
		if _, err := f.svc.Propose(ctx, c, update(other, draft(other.Scope, other.Category, "", "y"))); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("workspace %q: %v", ws, err)
		}
	}
	c.WorkspaceID = "other"
	if _, err := f.svc.Propose(ctx, c, update(other, draft(other.Scope, other.Category, "", "y"))); err != nil {
		t.Errorf("own workspace: %v", err)
	}
}
