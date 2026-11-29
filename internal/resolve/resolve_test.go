package resolve

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

var ctx = context.Background()

type fixture struct {
	st  *sqlite.Store
	svc *Service
}

func setup(t *testing.T) fixture {
	t.Helper()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "steward.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return fixture{st: st, svc: New(st, "local")}
}

func (f fixture) add(t *testing.T, s profile.Scope, c profile.Category, key, text string, sens profile.Sensitivity) profile.Entry {
	t.Helper()
	e, err := f.st.CreateEntry(ctx, "local", profile.Entry{Scope: s, Category: c, Key: key,
		Value: profile.Value{Text: text}, Sensitivity: sens, Source: profile.SourceUser})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// approve issues an approved key for agent with the default grant and
// returns a caller presenting it (stdio style: the agent must match).
func (f fixture) approve(t *testing.T, agent string) identity.Caller {
	t.Helper()
	key, _, err := identity.IssueKey(ctx, f.st, "local", agent, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.ReplaceGrant(ctx, grants.Default(ulid.Make().String(), "local", agent, time.Now())); err != nil {
		t.Fatal(err)
	}
	return identity.Caller{AgentID: agent, Key: key}
}

func with(c identity.Caller, ws, client, session string) identity.Caller {
	c.WorkspaceID, c.Client, c.SessionID = ws, client, session
	return c
}

func (f fixture) events(t *testing.T) []ledger.Event {
	t.Helper()
	evs, err := f.st.ListEvents(ctx, "local", store.LedgerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func texts(v View) []string {
	var out []string
	for _, e := range v.Entries {
		out = append(out, e.Value.Text)
	}
	return out
}

func refs(v View) []ledger.EntryRef {
	out := []ledger.EntryRef{}
	for _, e := range v.Entries {
		out = append(out, ledger.EntryRef{ID: e.ID, Version: e.Version})
	}
	return out
}

// Service-level version of the M1 done criterion: two agents receive their
// correctly merged profiles, and the ledger shows both reads with entry
// ids and versions.
func TestTwoAgentsGetTheirOwnMergedView(t *testing.T) {
	f := setup(t)
	n := profile.SensitivityNormal
	f.add(t, profile.UserScope(), profile.CategoryBoundary, "git.push_main", "Never push to main.", n)
	f.add(t, profile.UserScope(), profile.CategoryStyle, "length", "Short answers.", n)
	f.add(t, profile.AgentScope("codex"), profile.CategoryStyle, "length", "Detailed answers.", n)
	f.add(t, profile.AgentScope("claude-code"), profile.CategoryPreference, "", "Prefers Go.", n)
	f.add(t, profile.UserScope(), profile.CategoryContext, "employer", "secret", profile.SensitivityRestricted)

	cv, err := f.svc.Resolve(ctx, with(f.approve(t, "claude-code"), "", "Claude Code", "s1"), "write release notes")
	if err != nil {
		t.Fatal(err)
	}
	xv, err := f.svc.Resolve(ctx, with(f.approve(t, "codex"), "", "codex-cli", "s2"), "review a PR")
	if err != nil {
		t.Fatal(err)
	}

	if got, want := fmt.Sprint(texts(cv)), "[Never push to main. Short answers. Prefers Go.]"; got != want {
		t.Errorf("claude-code view = %s, want %s", got, want)
	}
	if got, want := fmt.Sprint(texts(xv)), "[Never push to main. Detailed answers.]"; got != want {
		t.Errorf("codex view = %s, want %s", got, want)
	}
	if len(xv.Entries[1].Shadowed) != 1 {
		t.Errorf("codex length entry shadowed = %v, want the user entry", xv.Entries[1].Shadowed)
	}

	evs := f.events(t)
	if len(evs) != 2 {
		t.Fatalf("ledger has %d events, want 2", len(evs))
	}
	for i, tc := range []struct {
		view            View
		agent, client   string
		session, reason string
	}{{cv, "claude-code", "Claude Code", "s1", "write release notes"}, {xv, "codex", "codex-cli", "s2", "review a PR"}} {
		e := evs[i]
		if e.ID != tc.view.AccessEventID || !e.TS.Equal(tc.view.ResolvedAt) {
			t.Errorf("event %d id/ts do not match the view", i)
		}
		if e.AgentID != tc.agent || e.Client != tc.client || e.SessionID != tc.session || e.Purpose != tc.reason ||
			!e.IdentityVerified || e.Decision != ledger.DecisionDelivered || e.GrantID == nil || *e.GrantID != tc.view.Access.GrantID || e.KeyID == "" {
			t.Errorf("event %d = %+v", i, e)
		}
		if fmt.Sprint(e.Entries) != fmt.Sprint(refs(tc.view)) {
			t.Errorf("event %d entries = %v, view delivered %v", i, e.Entries, refs(tc.view))
		}
	}
	if r := ledger.Verify(evs, nil); !r.OK {
		t.Errorf("verify = %+v", r)
	}
}

// The default grant does not include restricted entries.
func TestRestrictedNotDeliveredByDefault(t *testing.T) {
	f := setup(t)
	secret := f.add(t, profile.UserScope(), profile.CategoryContext, "employer", "ACME", profile.SensitivityRestricted)
	v, err := f.svc.Resolve(ctx, f.approve(t, "claude-code"), "p")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Entries) != 0 {
		t.Errorf("view = %+v", v.Entries)
	}
	if evs, _ := f.st.ListEvents(ctx, "local", store.LedgerFilter{EntryID: secret.ID}); len(evs) != 0 {
		t.Errorf("restricted entry recorded as delivered: %+v", evs)
	}
}

func TestWorkspaceScope(t *testing.T) {
	f := setup(t)
	n := profile.SensitivityNormal
	f.add(t, profile.UserScope(), profile.CategoryPreference, "lang", "English", n)
	f.add(t, profile.WorkspaceScope("kontor"), profile.CategoryPreference, "lang", "German", n)
	c := f.approve(t, "a")
	inWS, _ := f.svc.Resolve(ctx, with(c, "kontor", "", ""), "p")
	noWS, _ := f.svc.Resolve(ctx, c, "p")
	if fmt.Sprint(texts(inWS)) != "[German]" || fmt.Sprint(texts(noWS)) != "[English]" {
		t.Errorf("with workspace %v, without %v", texts(inWS), texts(noWS))
	}
	if evs := f.events(t); evs[0].WorkspaceID != "kontor" || evs[1].WorkspaceID != "" {
		t.Errorf("workspace not recorded: %q, %q", evs[0].WorkspaceID, evs[1].WorkspaceID)
	}
}

func TestEditsShowUpAsNewVersionsInTheLedger(t *testing.T) {
	f := setup(t)
	e := f.add(t, profile.UserScope(), profile.CategoryStyle, "tone", "v1", profile.SensitivityNormal)
	caller := f.approve(t, "a")
	f.svc.Resolve(ctx, caller, "p")
	if _, err := f.st.UpdateEntry(ctx, "local", e.ID, 1, profile.Entry{Scope: profile.UserScope(), Category: profile.CategoryStyle,
		Key: "tone", Value: profile.Value{Text: "v2"}, Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser}); err != nil {
		t.Fatal(err)
	}
	v, _ := f.svc.Resolve(ctx, caller, "p")
	if v.Entries[0].Version != 2 || v.Entries[0].Value.Text != "v2" {
		t.Errorf("view = %+v", v.Entries)
	}
	evs := f.events(t)
	if evs[0].Entries[0].Version != 1 || evs[1].Entries[0].Version != 2 {
		t.Errorf("ledger versions = %v, %v", evs[0].Entries, evs[1].Entries)
	}
}

func TestEmptyProfileIsStillRecorded(t *testing.T) {
	f := setup(t)
	v, err := f.svc.Resolve(ctx, f.approve(t, "a"), PurposeResourceRead)
	if err != nil {
		t.Fatal(err)
	}
	if v.Entries == nil || len(v.Entries) != 0 {
		t.Errorf("entries = %#v, want empty non-nil", v.Entries)
	}
	evs := f.events(t)
	if len(evs) != 1 || evs[0].Purpose != PurposeResourceRead || len(evs[0].Entries) != 0 {
		t.Errorf("events = %+v", evs)
	}
}

func TestInvalidRequestsRecordNothing(t *testing.T) {
	f := setup(t)
	f.add(t, profile.UserScope(), profile.CategoryStyle, "tone", "x", profile.SensitivityNormal)
	tests := []struct {
		name    string
		caller  identity.Caller
		purpose string
	}{
		{"no agent", identity.Caller{}, "p"},
		{"bad workspace", identity.Caller{AgentID: "a", WorkspaceID: "bad/ws"}, "p"},
		{"blank purpose", identity.Caller{AgentID: "a"}, "  "},
		{"long purpose", identity.Caller{AgentID: "a"}, string(make([]byte, 300))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := f.svc.Resolve(ctx, tt.caller, tt.purpose); !errors.Is(err, ErrInvalidRequest) {
				t.Errorf("error = %v, want ErrInvalidRequest", err)
			}
		})
	}
	if evs := f.events(t); len(evs) != 0 {
		t.Errorf("invalid requests recorded %d events", len(evs))
	}
}

// Resolves on two handles race with edits; every recorded event must match
// exactly what its view delivered, and the chain stays valid.
func TestConcurrentResolvesAndEditsStayConsistent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "steward.db")
	open := func() *sqlite.Store {
		st, err := sqlite.Open(ctx, path, sqlite.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		return st
	}
	a, b := open(), open()
	e, err := a.CreateEntry(ctx, "local", profile.Entry{Scope: profile.UserScope(), Category: profile.CategoryStyle,
		Key: "tone", Value: profile.Value{Text: "v1"}, Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser})
	if err != nil {
		t.Fatal(err)
	}
	svcs := []*Service{New(a, "local"), New(b, "local")}
	fa := fixture{st: a, svc: svcs[0]}
	callers := []identity.Caller{fa.approve(t, "agent-0"), fa.approve(t, "agent-1")}

	type result struct {
		v   View
		err error
	}
	results := make(chan result, 40)
	done := make(chan struct{})
	go func() { // editor
		defer close(done)
		for v := 1; v <= 20; v++ {
			if _, err := b.UpdateEntry(ctx, "local", e.ID, v, profile.Entry{Scope: profile.UserScope(), Category: profile.CategoryStyle,
				Key: "tone", Value: profile.Value{Text: fmt.Sprintf("v%d", v+1)}, Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser}); err != nil {
				t.Errorf("update: %v", err)
				return
			}
		}
	}()
	for i := 0; i < 40; i++ {
		go func(i int) {
			v, err := svcs[i%2].Resolve(ctx, callers[i%2], "p")
			results <- result{v, err}
		}(i)
	}
	var views []View
	for i := 0; i < 40; i++ {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		views = append(views, r.v)
	}
	<-done

	byID := map[string]ledger.Event{}
	evs := allEvents(t, a)
	for _, ev := range evs {
		byID[ev.ID] = ev
	}
	for _, v := range views {
		ev, ok := byID[v.AccessEventID]
		if !ok {
			t.Fatalf("view %s has no event", v.AccessEventID)
		}
		if fmt.Sprint(ev.Entries) != fmt.Sprint(refs(v)) {
			t.Errorf("event %s recorded %v, view delivered %v", ev.ID, ev.Entries, refs(v))
		}
		want := fmt.Sprintf("v%d", v.Entries[0].Version)
		if v.Entries[0].Value.Text != want {
			t.Errorf("view mixes version %d with text %q", v.Entries[0].Version, v.Entries[0].Value.Text)
		}
	}
	if r := ledger.Verify(evs, nil); !r.OK || r.Count != 40 {
		t.Errorf("verify = %+v", r)
	}
}

func allEvents(t *testing.T, st *sqlite.Store) []ledger.Event {
	t.Helper()
	evs, err := st.ListEvents(ctx, "local", store.LedgerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}
