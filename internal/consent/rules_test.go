package consent

import (
	"errors"
	"testing"
	"time"

	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/rules"
	"github.com/vibed-project/StewarD/internal/store"
)

func styleRule(agent string) rules.Input {
	return rules.Input{AgentID: agent, Kinds: []string{"create", "update"}, Categories: []string{"style"}, Scopes: []string{"agent"}}
}

func TestSetRuleNeedsAKeyAndReplaces(t *testing.T) {
	st, s := setup(t)
	if _, err := s.SetRule(ctx, styleRule("ghost")); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("rule for an unknown agent: %v", err)
	}
	if _, err := s.SetRule(ctx, rules.Input{AgentID: "a", Kinds: []string{"delete"}, Categories: []string{"style"}, Scopes: []string{"agent"}}); !errors.Is(err, rules.ErrInvalid) {
		t.Errorf("delete rule: %v", err)
	}
	pending(t, st, "a")
	v1, err := s.SetRule(ctx, styleRule("a"))
	if err != nil {
		t.Fatal(err)
	}
	if !v1.Active || v1.Approved24h != 0 || v1.LastUsedAt != nil || v1.DailyCap != rules.DefaultDailyCap || v1.OwnerID != "local" {
		t.Errorf("view = %+v", v1)
	}
	v2, err := s.SetRule(ctx, styleRule("a"))
	if err != nil {
		t.Fatal(err)
	}
	vs, err := s.Rules(ctx, "a")
	if err != nil || len(vs) != 2 || vs[0].ID != v2.ID || !vs[0].Active || vs[1].Active || vs[1].RevokedAt == nil {
		t.Fatalf("rules = %+v %v", vs, err)
	}
	if _, err := s.RevokeRule(ctx, v1.ID); !errors.Is(err, store.ErrInvalidState) {
		t.Errorf("revoke a replaced rule: %v", err)
	}
	rv, err := s.RevokeRule(ctx, v2.ID)
	if err != nil || rv.Active {
		t.Fatalf("revoke: %+v %v", rv, err)
	}
}

func TestRuleViewCountsTheLastDay(t *testing.T) {
	st, s := setup(t)
	k := pending(t, st, "a")
	v, err := s.SetRule(ctx, styleRule("a"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		p, err := st.CreateProposal(ctx, "local", store.Proposal{AgentID: "a", KeyID: k.ID, Kind: store.ProposeCreate,
			Draft: &store.EntryDraft{Scope: profile.AgentScope("a"), Category: "style", Value: profile.Value{Text: "x"}}, Reason: "r"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetProposalStatus(ctx, "local", p.ID, store.ProposalApproved, "rule:"+v.ID, "E", 1, store.ProposalPending); err != nil {
			t.Fatal(err)
		}
	}
	vs, _ := s.Rules(ctx, "")
	if len(vs) != 1 || vs[0].Approved24h != 2 || vs[0].LastUsedAt == nil {
		t.Fatalf("now = %+v", vs)
	}
	s.Now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	vs, _ = s.Rules(ctx, "")
	if vs[0].Approved24h != 0 || vs[0].LastUsedAt == nil {
		t.Errorf("a day later = %+v", vs[0])
	}
}

func TestRevokeAgentRevokesItsRule(t *testing.T) {
	st, s := setup(t)
	pending(t, st, "a")
	if _, err := s.SetRule(ctx, styleRule("a")); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeAgent(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if r, _ := st.CurrentRule(ctx, "local", "a"); r != nil {
		t.Errorf("rule left: %+v", r)
	}
	if _, err := s.SetRule(ctx, styleRule("a")); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("rule for a revoked agent: %v", err)
	}
}
