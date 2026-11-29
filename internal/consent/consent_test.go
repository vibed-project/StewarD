package consent

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibed-project/StewarD/internal/grants"
	"github.com/vibed-project/StewarD/internal/identity"
	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
	"github.com/vibed-project/StewarD/internal/store/sqlite"
)

var ctx = context.Background()

func setup(t *testing.T) (*sqlite.Store, *Service) {
	t.Helper()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "steward.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, New(st, "local")
}

func pending(t *testing.T, st *sqlite.Store, agent string) store.ClientKey {
	t.Helper()
	key, _ := identity.MintKey()
	k, _, err := identity.RegisterStdioKey(ctx, st, "local", agent, key, "")
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestApproveKeyKeepsAnActiveGrant(t *testing.T) {
	st, s := setup(t)
	k1 := pending(t, st, "a")
	_, g1, err := s.ApproveKey(ctx, k1.ID, &grants.Input{Categories: []string{"style"}})
	if err != nil {
		t.Fatal(err)
	}
	// A second key for the same agent (another machine) keeps the grant.
	k2 := pending(t, st, "a")
	_, g2, err := s.ApproveKey(ctx, k2.ID, nil)
	if err != nil || g2.ID != g1.ID {
		t.Fatalf("second key: grant %s, want %s (%v)", g2.ID, g1.ID, err)
	}
	// Approving a key of an agent without a grant creates the default one.
	k3 := pending(t, st, "b")
	_, g3, _ := s.ApproveKey(ctx, k3.ID, nil)
	if fmt.Sprint(g3.Categories) != fmt.Sprint(profile.Categories()) || fmt.Sprint(g3.Scopes) != fmt.Sprint(grants.DefaultScopes()) {
		t.Errorf("default grant = %+v", g3)
	}
}

func TestApproveRequestExtendsTheActiveGrant(t *testing.T) {
	st, s := setup(t)
	k := pending(t, st, "a")
	exp := time.Now().Add(time.Hour)
	if _, _, err := s.ApproveKey(ctx, k.ID, &grants.Input{Categories: []string{"style"}, Scopes: []string{"user"},
		IncludeRestricted: true, ExpiresAt: &exp}); err != nil {
		t.Fatal(err)
	}
	r, _ := st.CreateRequest(ctx, "local", store.AccessRequest{AgentID: "a", KeyID: k.ID,
		Categories: []profile.Category{profile.CategoryContext}, Reason: "tz"})
	_, g, err := s.ApproveRequest(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(g.Categories) != "[boundary style context]" || fmt.Sprint(g.Scopes) != "[user]" || !g.IncludeRestricted ||
		g.ExpiresAt == nil || !g.ExpiresAt.Equal(exp.UTC().Truncate(time.Millisecond)) {
		t.Errorf("extended grant = %+v", g)
	}

	// Without an active grant: the requested categories, default scopes.
	k2 := pending(t, st, "b")
	r2, _ := st.CreateRequest(ctx, "local", store.AccessRequest{AgentID: "b", KeyID: k2.ID,
		Categories: []profile.Category{profile.CategoryStyle}, Reason: "tone"})
	_, g2, err := s.ApproveRequest(ctx, r2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(g2.Categories) != "[boundary style]" || fmt.Sprint(g2.Scopes) != fmt.Sprint(grants.DefaultScopes()) {
		t.Errorf("new grant = %+v", g2)
	}
	if got, _ := st.GetKey(ctx, "local", k2.ID); got.Status != store.KeyApproved {
		t.Errorf("pending key not approved: %s", got.Status)
	}

	// A request whose key was revoked cannot be approved.
	k3 := pending(t, st, "c")
	r3, _ := st.CreateRequest(ctx, "local", store.AccessRequest{AgentID: "c", KeyID: k3.ID,
		Categories: []profile.Category{profile.CategoryStyle}, Reason: "x"})
	st.RevokeKey(ctx, "local", k3.ID)
	if _, _, err := s.ApproveRequest(ctx, r3.ID); !errors.Is(err, store.ErrInvalidState) {
		t.Errorf("revoked key request: %v", err)
	}
	if got, _ := st.GetRequest(ctx, "local", r3.ID); got.Status != store.RequestOpen {
		t.Errorf("failed approval changed the request: %s", got.Status)
	}
}

func TestAgentsSummary(t *testing.T) {
	st, s := setup(t)
	kp := pending(t, st, "pending-agent")
	ka := pending(t, st, "approved-agent")
	s.ApproveKey(ctx, ka.ID, nil)
	kr := pending(t, st, "revoked-agent")
	st.RevokeKey(ctx, "local", kr.ID)
	// Ledger-only agent (an M1 read and a denied keyless read).
	st.AppendEvent(ctx, ledger.Draft{OwnerID: "local", AgentID: "m1-agent", Purpose: "p", Decision: ledger.DecisionDenied})
	st.AppendEvent(ctx, ledger.Draft{OwnerID: "local", AgentID: "approved-agent", Purpose: "p", Decision: ledger.DecisionDelivered, IdentityVerified: true})
	st.CreateRequest(ctx, "local", store.AccessRequest{AgentID: "pending-agent", KeyID: kp.ID,
		Categories: []profile.Category{profile.CategoryStyle}, Reason: "x"})

	as, err := s.Agents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]Agent{}
	for _, a := range as {
		by[a.AgentID] = a
	}
	for id, want := range map[string]AgentStatus{
		"pending-agent": AgentPending, "approved-agent": AgentApproved, "revoked-agent": AgentRevoked, "m1-agent": AgentUnknown,
	} {
		if by[id].Status != want {
			t.Errorf("%s status = %s, want %s", id, by[id].Status, want)
		}
	}
	if a := by["approved-agent"]; !a.IdentityVerified || a.ActiveGrant == nil || !a.ActiveGrant.Active || a.Reads != 1 {
		t.Errorf("approved agent = %+v", a)
	}
	if a := by["m1-agent"]; a.Attempts != 1 || a.Reads != 0 || len(a.Keys) != 0 {
		t.Errorf("ledger-only agent = %+v", a)
	}
	if a := by["pending-agent"]; a.OpenRequest == nil || a.ActiveGrant != nil {
		t.Errorf("pending agent = %+v", a)
	}
	if _, err := s.Agent(ctx, "ghost"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Agent(ghost) = %v", err)
	}
}

func TestRevokeAgentAndSetGrant(t *testing.T) {
	st, s := setup(t)
	if err := s.RevokeAgent(ctx, "ghost"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("revoke ghost: %v", err)
	}
	k := pending(t, st, "a")
	if _, err := s.SetGrant(ctx, "a", grants.Input{Categories: []string{"style"}}); err != nil {
		t.Fatalf("grant for a pending agent: %v", err)
	}
	if err := s.RevokeAgent(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetKey(ctx, "local", k.ID); got.Status != store.KeyRevoked {
		t.Errorf("key = %s", got.Status)
	}
	if g, _ := st.CurrentGrant(ctx, "local", "a"); g != nil {
		t.Errorf("grant left: %+v", g)
	}
	if _, err := s.SetGrant(ctx, "a", grants.Input{}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("grant for a revoked agent: %v", err)
	}
	if _, _, err := s.IssueKey(ctx, "bad id"); !errors.Is(err, grants.ErrInvalid) {
		t.Errorf("issue bad id: %v", err)
	}
}
