package export

import (
	"context"

	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/store"
)

// Stored is the verification of an owner's ledger and imported ledgers
// as they are in the database.
type Stored struct {
	Own      ledger.Result
	Imported []store.ImportedLedger
	Results  []ledger.Result // one per Imported
}

// OK reports whether every chain verified.
func (s Stored) OK() bool {
	ok := s.Own.OK
	for _, r := range s.Results {
		ok = ok && r.OK
	}
	return ok
}

// VerifyStored verifies the owner's chain against expected (if set) and
// the chains the owner imported, with the links between them
// (ledger.VerifyAll).
//
// The chain and the imported chains are two reads. An import writes both
// in one transaction, but a read between them may see one without the
// other, so a failed check reads once more; real damage fails both times.
func VerifyStored(ctx context.Context, r store.LedgerReader, owner string, expected *ledger.Head) (Stored, error) {
	var s Stored
	for try := 0; try < 2; try++ {
		evs, err := r.ListEvents(ctx, owner, store.LedgerFilter{})
		if err != nil {
			return Stored{}, err
		}
		ls, err := r.ListImportedLedgers(ctx, owner)
		if err != nil {
			return Stored{}, err
		}
		chains := make([]ledger.Chain, len(ls))
		for i, l := range ls {
			chains[i] = ledger.Chain{OwnerID: l.SourceOwnerID, Events: l.Events}
		}
		own, imp := ledger.VerifyAll(evs, expected, chains)
		s = Stored{Own: own, Imported: ls, Results: imp}
		if s.OK() {
			break
		}
	}
	return s, nil
}
