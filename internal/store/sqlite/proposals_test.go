package sqlite

import (
	"testing"

	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/store"
)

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
