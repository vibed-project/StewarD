package resolve

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

// registerPending creates a stdio-style pending key for agent.
func (f fixture) registerPending(t *testing.T, agent string) (identity.Caller, store.ClientKey) {
	t.Helper()
	key, _ := identity.MintKey()
	k, _, err := identity.RegisterStdioKey(ctx, f.st, "local", agent, key, "")
	if err != nil {
		t.Fatal(err)
	}
	return identity.Caller{AgentID: agent, Key: key}, k
}

func (f fixture) resolve(t *testing.T, c identity.Caller) View {
	t.Helper()
	v, err := f.svc.Resolve(ctx, c, "p")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (f fixture) lastEvent(t *testing.T) ledger.Event {
	t.Helper()
	evs := f.events(t)
	return evs[len(evs)-1]
}

// Service-level M2 done criterion: a new agent gets nothing until the user
// approves it, and revoking stops the next resolve.
func TestNewAgentGetsNothingUntilApprovedAndRevokeStopsNextResolve(t *testing.T) {
	f := setup(t)
	f.add(t, profile.UserScope(), profile.CategoryBoundary, "", "Never push to main.", profile.SensitivityNormal)
	f.add(t, profile.UserScope(), profile.CategoryContext, "tz", "Europe/Berlin", profile.SensitivityPublic)
	c, k := f.registerPending(t, "claude-code")

	v := f.resolve(t, c)
	if v.Access.Decision != ledger.DecisionPending || len(v.Entries) != 0 || v.IdentityVerified {
		t.Fatalf("pending view = %+v", v)
	}
	if v.Access.KeyFingerprint != k.Fingerprint || !strings.Contains(v.Access.Message, identity.FormatFingerprint(k.Fingerprint)) {
		t.Errorf("pending view does not name the fingerprint: %+v", v.Access)
	}
	if ev := f.lastEvent(t); ev.Decision != ledger.DecisionPending || ev.KeyID != k.ID || len(ev.Entries) != 0 || ev.GrantID != nil {
		t.Errorf("pending event = %+v", ev)
	}

	if _, err := f.st.ApproveKey(ctx, "local", k.ID); err != nil {
		t.Fatal(err)
	}
	g, err := f.st.ReplaceGrant(ctx, grants.Default("G1", "local", "claude-code", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	v = f.resolve(t, c)
	if v.Access.Decision != ledger.DecisionDelivered || v.Access.GrantID != g.ID || !v.IdentityVerified ||
		fmt.Sprint(texts(v)) != "[Never push to main. Europe/Berlin]" {
		t.Fatalf("approved view = %+v", v)
	}

	if _, err := f.st.RevokeGrant(ctx, "local", g.ID); err != nil {
		t.Fatal(err)
	}
	v = f.resolve(t, c)
	if v.Access.Decision != ledger.DecisionDenied || len(v.Entries) != 0 || !v.IdentityVerified {
		t.Fatalf("after grant revoke = %+v", v)
	}

	if _, err := f.st.ReplaceGrant(ctx, grants.Default("G2", "local", "claude-code", time.Now())); err != nil {
		t.Fatal(err)
	}
	if v = f.resolve(t, c); v.Access.Decision != ledger.DecisionDelivered {
		t.Fatalf("after new grant = %+v", v)
	}
	if _, err := f.st.RevokeKey(ctx, "local", k.ID); err != nil {
		t.Fatal(err)
	}
	if v = f.resolve(t, c); v.Access.Decision != ledger.DecisionDenied || len(v.Entries) != 0 || v.IdentityVerified {
		t.Fatalf("after key revoke = %+v", v)
	}

	var got []string
	for _, ev := range f.events(t) {
		got = append(got, string(ev.Decision))
	}
	if fmt.Sprint(got) != "[pending delivered denied delivered denied]" {
		t.Errorf("ledger decisions = %v", got)
	}
	if r := ledger.Verify(f.events(t), nil); !r.OK {
		t.Errorf("verify = %+v", r)
	}
}

// The decision table in spec/access.md.
func TestDecisionTable(t *testing.T) {
	f := setup(t)
	f.add(t, profile.UserScope(), profile.CategoryStyle, "", "Brief.", profile.SensitivityPublic)
	clock := time.Now()
	f.svc.Now = func() time.Time { return clock }

	approved := f.approve(t, "approved")
	pending, _ := f.registerPending(t, "pending")
	revoked, rk := f.registerPending(t, "revoked")
	f.st.RevokeKey(ctx, "local", rk.ID)
	noGrant, _, _ := identity.IssueKey(ctx, f.st, "local", "no-grant", "")
	expiring, _, _ := identity.IssueKey(ctx, f.st, "local", "expiring", "")
	exp := clock.Add(time.Hour)
	eg, _ := grants.New(grants.Input{ExpiresAt: &exp}, "GE", "local", "expiring", clock)
	f.st.ReplaceGrant(ctx, eg)
	unknown, _ := identity.MintKey()

	tests := []struct {
		name      string
		caller    identity.Caller
		advance   time.Duration
		want      ledger.Decision
		wantAgent string
		verified  bool
		hasKey    bool
	}{
		{"no key", identity.Caller{AgentID: "x"}, 0, ledger.DecisionDenied, "x", false, false},
		{"malformed key", identity.Caller{AgentID: "x", Key: "stwd_garbage"}, 0, ledger.DecisionDenied, "x", false, false},
		{"unknown key", identity.Caller{AgentID: "x", Key: unknown}, 0, ledger.DecisionDenied, "x", false, false},
		{"key of another agent (stdio)", identity.Caller{AgentID: "impostor", Key: approved.Key}, 0, ledger.DecisionDenied, "impostor", false, true},
		{"revoked key", revoked, 0, ledger.DecisionDenied, "revoked", false, true},
		{"pending key", pending, 0, ledger.DecisionPending, "pending", false, true},
		{"approved, no grant", identity.Caller{AgentID: "no-grant", Key: noGrant}, 0, ledger.DecisionDenied, "no-grant", true, true},
		{"approved, grant not yet expired", identity.Caller{AgentID: "expiring", Key: expiring}, 59 * time.Minute, ledger.DecisionDelivered, "expiring", true, true},
		{"approved, grant expired", identity.Caller{AgentID: "expiring", Key: expiring}, 61 * time.Minute, ledger.DecisionDenied, "expiring", true, true},
		{"approved with grant", approved, 0, ledger.DecisionDelivered, "approved", true, true},
		{"HTTP: agent comes from the key", identity.Caller{AgentID: "label", AgentFromKey: true, Key: approved.Key}, 0, ledger.DecisionDelivered, "approved", true, true},
		{"HTTP: no key keeps the label", identity.Caller{AgentID: "label", AgentFromKey: true}, 0, ledger.DecisionDenied, "label", false, false},
		{"HTTP: pending key", identity.Caller{AgentID: "label", AgentFromKey: true, Key: pending.Key}, 0, ledger.DecisionPending, "pending", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := clock.Add(tt.advance)
			f.svc.Now = func() time.Time { return now }
			v := f.resolve(t, tt.caller)
			ev := f.lastEvent(t)
			if v.Access.Decision != tt.want || ev.Decision != tt.want || v.AgentID != tt.wantAgent || ev.AgentID != tt.wantAgent ||
				v.IdentityVerified != tt.verified || ev.IdentityVerified != tt.verified || (ev.KeyID != "") != tt.hasKey {
				t.Fatalf("view %+v\nevent %+v", v, ev)
			}
			if delivered := tt.want == ledger.DecisionDelivered; delivered != (len(v.Entries) > 0) || delivered != (ev.GrantID != nil) {
				t.Errorf("entries %v grant %v for decision %s", v.Entries, ev.GrantID, tt.want)
			}
			if v.Access.Message == "" {
				t.Error("no message")
			}
		})
	}
}

func TestGrantShapesTheView(t *testing.T) {
	f := setup(t)
	n := profile.SensitivityNormal
	f.add(t, profile.UserScope(), profile.CategoryBoundary, "", "B user", n)
	f.add(t, profile.WorkspaceScope("kontor"), profile.CategoryBoundary, "", "B kontor", n)
	f.add(t, profile.UserScope(), profile.CategoryStyle, "tone", "S user", n)
	f.add(t, profile.AgentScope("a"), profile.CategoryStyle, "tone", "S agent", profile.SensitivityRestricted)
	f.add(t, profile.UserScope(), profile.CategoryContext, "", "C normal", n)
	f.add(t, profile.UserScope(), profile.CategoryContext, "", "C public", profile.SensitivityPublic)
	key, _, _ := identity.IssueKey(ctx, f.st, "local", "a", "")
	c := identity.Caller{AgentID: "a", WorkspaceID: "kontor", Key: key}

	grant := func(in grants.Input) {
		t.Helper()
		g, err := grants.New(in, fmt.Sprint(time.Now().UnixNano()), "local", "a", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.st.ReplaceGrant(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name string
		in   grants.Input
		want string
	}{
		{"style only, user scope", grants.Input{Categories: []string{"style"}, Scopes: []string{"user"}},
			"[B user S user C public]"},
		{"style only, all scopes", grants.Input{Categories: []string{"style"}},
			"[B user B kontor S user C public]"},
		{"restricted allowed: agent entry wins", grants.Input{Categories: []string{"style"}, IncludeRestricted: true},
			"[B user B kontor S agent C public]"},
		{"everything", grants.Input{IncludeRestricted: true},
			"[B user B kontor S agent C normal C public]"},
		{"own agent scope only", grants.Input{Scopes: []string{"agent"}}, "[]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			grant(tt.in)
			v := f.resolve(t, c)
			if got := fmt.Sprint(texts(v)); got != tt.want && !(tt.want == "[]" && len(v.Entries) == 0) {
				t.Errorf("view = %s, want %s", got, tt.want)
			}
			if ev := f.lastEvent(t); fmt.Sprint(ev.Entries) != fmt.Sprint(refs(v)) {
				t.Errorf("ledger %v, view %v", ev.Entries, refs(v))
			}
		})
	}
}

func TestUseIsRecordedOnTheKey(t *testing.T) {
	f := setup(t)
	c := f.approve(t, "a")
	c.Client = "Claude Code 2"
	f.resolve(t, c)
	keys, _ := f.st.ListKeys(ctx, "local", "a")
	if len(keys) != 1 || keys[0].LastUsedAt == nil || keys[0].Client != "Claude Code 2" {
		t.Errorf("key = %+v", keys)
	}
	// A key presented for the wrong agent is not marked as used.
	f.resolve(t, identity.Caller{AgentID: "b", Key: c.Key})
	after, _ := f.st.GetKey(ctx, "local", keys[0].ID)
	if !after.LastUsedAt.Equal(*keys[0].LastUsedAt) {
		t.Error("wrong-agent use touched the key")
	}
}

// A revocation committed while resolves run is seen by every resolve that
// starts after it: in ledger order, no delivery follows a denial.
func TestRevokeRacesResolves(t *testing.T) {
	f := setup(t)
	f.add(t, profile.UserScope(), profile.CategoryStyle, "", "x", profile.SensitivityNormal)
	c := f.approve(t, "a")
	g, _ := f.st.CurrentGrant(ctx, "local", "a")

	var wg sync.WaitGroup
	stop := make(chan struct{})
	stopped := false
	halt := func() {
		if !stopped {
			stopped = true
			close(stop)
			wg.Wait()
		}
	}
	defer halt()
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := f.svc.Resolve(ctx, c, "p"); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	if _, err := f.st.RevokeGrant(ctx, "local", g.ID); err != nil {
		t.Fatal(err)
	}
	after := f.resolve(t, c)
	time.Sleep(50 * time.Millisecond)
	halt()

	if after.Access.Decision != ledger.DecisionDenied {
		t.Fatalf("resolve after revoke = %s", after.Access.Decision)
	}
	seenDenied, delivered, denied := false, 0, 0
	for _, ev := range f.events(t) {
		switch ev.Decision {
		case ledger.DecisionDenied:
			seenDenied = true
			denied++
		case ledger.DecisionDelivered:
			delivered++
			if seenDenied {
				t.Fatalf("delivery at seq %d after a denial", ev.Seq)
			}
		}
	}
	if delivered == 0 || denied < 2 {
		t.Errorf("race did not exercise both sides: %d delivered, %d denied", delivered, denied)
	}
}

func TestRequestAccess(t *testing.T) {
	f := setup(t)
	pending, pk := f.registerPending(t, "new-agent")
	approved := f.approve(t, "old-agent")
	revoked, rk := f.registerPending(t, "gone")
	f.st.RevokeKey(ctx, "local", rk.ID)
	unknown, _ := identity.MintKey()

	r, err := f.svc.RequestAccess(ctx, pending, []string{"context", "style"}, "need your time zone")
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != store.RequestOpen || r.AgentID != "new-agent" || r.KeyID != pk.ID ||
		fmt.Sprint(r.Categories) != "[style context]" {
		t.Errorf("request = %+v", r)
	}
	r2, err := f.svc.RequestAccess(ctx, identity.Caller{AgentID: "label", AgentFromKey: true, Key: approved.Key}, []string{"preference"}, "x")
	if err != nil || r2.AgentID != "old-agent" {
		t.Fatalf("HTTP-style request: %+v %v", r2, err)
	}
	if _, err := f.svc.RequestAccess(ctx, pending, []string{"preference"}, "again"); err != nil {
		t.Fatal(err)
	}
	if first, _ := f.st.GetRequest(ctx, "local", r.ID); first.Status != store.RequestSuperseded {
		t.Errorf("first request = %s, want superseded", first.Status)
	}

	for _, tc := range []struct {
		name   string
		caller identity.Caller
		cats   []string
		reason string
		want   error
	}{
		{"no key", identity.Caller{AgentID: "x"}, []string{"style"}, "r", ErrNotAllowed},
		{"unknown key", identity.Caller{AgentID: "x", Key: unknown}, []string{"style"}, "r", ErrNotAllowed},
		{"revoked key", revoked, []string{"style"}, "r", ErrNotAllowed},
		{"wrong agent", identity.Caller{AgentID: "impostor", Key: approved.Key}, []string{"style"}, "r", ErrNotAllowed},
		{"no categories", pending, nil, "r", ErrInvalidRequest},
		{"unknown category", pending, []string{"mood"}, "r", ErrInvalidRequest},
		{"repeated category", pending, []string{"style", "style"}, "r", ErrInvalidRequest},
		{"blank reason", pending, []string{"style"}, "  ", ErrInvalidRequest},
		{"long reason", pending, []string{"style"}, strings.Repeat("x", 257), ErrInvalidRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := f.svc.RequestAccess(ctx, tc.caller, tc.cats, tc.reason); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
	if all, _ := f.st.ListRequests(ctx, "local", ""); len(all) != 3 {
		t.Errorf("requests = %d, want 3", len(all))
	}
	if evs := f.events(t); len(evs) != 0 {
		t.Errorf("requests wrote %d access events", len(evs))
	}
}

// A stricter typed boundary replaces a looser one in the view; the ledger
// lists only what was delivered (ADR-0010).
func TestTightenedBoundaryThroughResolve(t *testing.T) {
	f := setup(t)
	mk := func(s profile.Scope, actions string) profile.Entry {
		t.Helper()
		e, err := f.st.CreateEntry(ctx, "local", profile.Entry{Scope: s, Category: profile.CategoryBoundary, Key: "git",
			Value:  profile.Value{Text: "No pushes to " + actions, Data: []byte(`{"actions":[` + actions + `]}`)},
			Schema: []byte(`{"template":"forbidden_actions"}`), Sensitivity: profile.SensitivityNormal, Source: profile.SourceUser})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	strict := mk(profile.UserScope(), `"git.push:main","git.push:release"`)
	loose := mk(profile.AgentScope("a"), `"git.push:main"`)
	v := f.resolve(t, f.approve(t, "a"))
	if len(v.Entries) != 1 || v.Entries[0].ID != strict.ID || fmt.Sprint(v.Entries[0].Tightened) != "["+loose.ID+"]" ||
		string(v.Entries[0].Schema) != `{"template":"forbidden_actions"}` || v.Entries[0].Value.Data == nil {
		t.Fatalf("view = %+v", v.Entries)
	}
	if ev := f.lastEvent(t); len(ev.Entries) != 1 || ev.Entries[0].ID != strict.ID {
		t.Errorf("ledger = %+v", ev.Entries)
	}
}
