package sqlite

import (
	"errors"
	"testing"

	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/profile"
	"github.com/vibed-project/StewarD/internal/store"
)

func draftOf(text string) *store.EntryDraft {
	return &store.EntryDraft{Scope: profile.UserScope(), Category: profile.CategoryStyle, Key: "tone",
		Value: profile.Value{Text: text}, Sensitivity: profile.SensitivityNormal}
}

func TestProposalLifecycle(t *testing.T) {
	s := open(t)
	k, _ := s.CreateKey(ctx, "local", newKey("claude-code", 'a', store.KeyApproved))
	create, err := s.CreateProposal(ctx, "local", store.Proposal{AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeCreate,
		Draft: draftOf("Answer in German."), Reason: "you wrote in German twice"})
	if err != nil || create.Status != store.ProposalPending || create.ID == "" {
		t.Fatalf("create: %+v %v", create, err)
	}
	got, _ := s.GetProposal(ctx, "local", create.ID)
	if got.Draft == nil || got.Draft.Value.Text != "Answer in German." || got.Draft.Scope != profile.UserScope() || got.TargetEntryID != "" {
		t.Fatalf("round trip = %+v", got)
	}

	upd1, _ := s.CreateProposal(ctx, "local", store.Proposal{AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeUpdate,
		TargetEntryID: "E1", TargetVersion: 3, Draft: draftOf("v4"), Reason: "r1"})
	upd2, _ := s.CreateProposal(ctx, "local", store.Proposal{AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeDelete,
		TargetEntryID: "E1", TargetVersion: 3, Reason: "r2"})
	if p, _ := s.GetProposal(ctx, "local", upd1.ID); p.Status != store.ProposalSuperseded || p.DecidedAt == nil {
		t.Errorf("same-target proposal not superseded: %+v", p)
	}
	if n, _ := s.CountPending(ctx, "local", "claude-code"); n != 2 {
		t.Errorf("pending = %d, want 2", n)
	}
	if l, _ := s.ListProposals(ctx, "local", store.ProposalFilter{Status: store.ProposalPending}); len(l) != 2 || l[0].ID != upd2.ID {
		t.Errorf("pending list = %+v", l)
	}

	stale, err := s.SetProposalStatus(ctx, "local", upd2.ID, store.ProposalStale, "", 0, store.ProposalPending)
	if err != nil || stale.Status != store.ProposalStale || stale.DecidedAt != nil {
		t.Fatalf("stale: %+v %v", stale, err)
	}
	ap, err := s.SetProposalStatus(ctx, "local", create.ID, store.ProposalApproved, "E9", 1, store.ProposalPending, store.ProposalStale)
	if err != nil || ap.ResultEntryID != "E9" || ap.ResultVersion != 1 || ap.DecidedAt == nil {
		t.Fatalf("approve: %+v %v", ap, err)
	}
	if _, err := s.SetProposalStatus(ctx, "local", create.ID, store.ProposalRejected, "", 0, store.ProposalPending, store.ProposalStale); !errors.Is(err, store.ErrInvalidState) {
		t.Errorf("decide twice: %v", err)
	}
	if _, err := s.SetProposalStatus(ctx, "local", upd2.ID, store.ProposalApproved, "", 0, store.ProposalStale); err == nil {
		t.Error("approved without a result entry")
	}
	if _, err := s.GetProposal(ctx, "other", create.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("other owner: %v", err)
	}

	for name, p := range map[string]store.Proposal{
		"create with target": {AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeCreate, TargetEntryID: "E1", TargetVersion: 1, Draft: draftOf("x"), Reason: "r"},
		"update no target":   {AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeUpdate, Draft: draftOf("x"), Reason: "r"},
		"update no version":  {AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeUpdate, TargetEntryID: "E1", Draft: draftOf("x"), Reason: "r"},
		"delete with draft":  {AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeDelete, TargetEntryID: "E1", TargetVersion: 1, Draft: draftOf("x"), Reason: "r"},
		"create no draft":    {AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeCreate, Reason: "r"},
		"no reason":          {AgentID: "claude-code", KeyID: k.ID, Kind: store.ProposeCreate, Draft: draftOf("x")},
		"unknown key":        {AgentID: "claude-code", KeyID: "nope", Kind: store.ProposeCreate, Draft: draftOf("x"), Reason: "r"},
		"unknown kind":       {AgentID: "claude-code", KeyID: k.ID, Kind: "merge", Draft: draftOf("x"), Reason: "r"},
	} {
		if _, err := s.CreateProposal(ctx, "local", p); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestCheckRecordRoundTrip(t *testing.T) {
	s := open(t)
	g, zero, three := "G1", 0, 3
	s.AppendEvent(ctx, ledger.Draft{OwnerID: "local", AgentID: "a", Purpose: "p", Decision: ledger.DecisionDenied})
	for _, d := range []ledger.Draft{
		{OwnerID: "local", AgentID: "a", Purpose: "check_outcome", Kind: ledger.KindCheck, KeyID: "K1", GrantID: &g, IdentityVerified: true,
			Entries: []ledger.EntryRef{{ID: "E1", Version: 2}}, Outcome: ledger.OutcomePass, ErrorCount: &zero},
		{OwnerID: "local", AgentID: "a", Purpose: "check_outcome", Kind: ledger.KindCheck, KeyID: "K1", GrantID: &g, IdentityVerified: true,
			Entries: []ledger.EntryRef{{ID: "E1", Version: 2}}, Outcome: ledger.OutcomeFail, ErrorCount: &three},
	} {
		if _, err := s.AppendEvent(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	evs, _ := s.ListEvents(ctx, "local", store.LedgerFilter{})
	if evs[0].Kind != "" || evs[0].ErrorCount != nil || evs[1].Kind != ledger.KindCheck || evs[1].Outcome != ledger.OutcomePass ||
		evs[1].ErrorCount == nil || *evs[1].ErrorCount != 0 || *evs[2].ErrorCount != 3 {
		t.Fatalf("round trip = %+v", evs)
	}
	if r := verifyStored(t, s, "local"); !r.OK {
		t.Errorf("verify: %+v", r)
	}
	if _, err := s.DB().Exec(`DROP TRIGGER access_events_no_update`); err != nil {
		t.Fatal(err)
	}
	s.DB().Exec(`UPDATE access_events SET outcome = 'pass', error_count = 0 WHERE seq = 3`)
	if r := verifyStored(t, s, "local"); r.OK || r.Broken != 3 {
		t.Errorf("flipped outcome not detected: %+v", r)
	}
}
