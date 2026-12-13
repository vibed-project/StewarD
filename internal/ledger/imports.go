package ledger

import "fmt"

// Chain is one owner's events in stored order, as kept for an imported
// ledger (spec/export.md).
type Chain struct {
	OwnerID string
	Events  []Event
}

// VerifyAll verifies an owner's own chain and the chains the owner
// imported (spec/export.md, Offline verification), and checks the links
// between them:
//
//   - every import record, in any chain, names in its import_head the
//     head of exactly one imported chain;
//   - every non-empty imported chain is named by exactly one import
//     record.
//
// expected, if set, is a recorded head of the own chain. A chain that is
// broken by itself keeps that result; otherwise a link problem breaks
// it: at the import record's seq, or for an imported chain no record
// names, at its last seq.
func VerifyAll(own []Event, expected *Head, imported []Chain) (Result, []Result) {
	ownRes := Verify(own, expected)
	impRes := make([]Result, len(imported))
	for i, c := range imported {
		impRes[i] = Verify(c.Events, nil)
		if impRes[i].OK && len(c.Events) > 0 && c.Events[0].OwnerID != c.OwnerID {
			impRes[i] = Result{Broken: c.Events[0].Seq,
				Reason: fmt.Sprintf("record belongs to %q, the chain to %q", c.Events[0].OwnerID, c.OwnerID)}
		}
	}

	// Heads of the non-empty imported chains, and how often each is named.
	heads := map[ImportHead][]int{}
	for i, c := range imported {
		if n := len(c.Events); n > 0 {
			k := ImportHead{OwnerID: c.OwnerID, Seq: c.Events[n-1].Seq, Hash: c.Events[n-1].Hash}
			heads[k] = append(heads[k], i)
		}
	}
	named := make([]int, len(imported))
	link := func(events []Event, res *Result) {
		for _, e := range events {
			if e.Kind != KindImport || e.ImportHead == nil {
				continue
			}
			switch idx := heads[*e.ImportHead]; len(idx) {
			case 1:
				named[idx[0]]++
			case 0:
				breakAt(res, e.Seq, fmt.Sprintf("the import record names %s's head seq %d, but no imported chain ends there",
					e.ImportHead.OwnerID, e.ImportHead.Seq))
			default:
				breakAt(res, e.Seq, fmt.Sprintf("the import record names a head that %d imported chains share", len(idx)))
			}
		}
	}
	link(own, &ownRes)
	for i, c := range imported {
		link(c.Events, &impRes[i])
	}
	for i, c := range imported {
		n := len(c.Events)
		switch {
		case n == 0 || named[i] == 1:
		case named[i] == 0:
			breakAt(&impRes[i], c.Events[n-1].Seq, "no import record names this chain's head")
		default:
			breakAt(&impRes[i], c.Events[n-1].Seq, fmt.Sprintf("%d import records name this chain's head", named[i]))
		}
	}
	return ownRes, impRes
}

// breakAt marks an intact result broken at seq, counting the records
// before it as verified, as Verify does; a chain already broken keeps its
// first failure.
func breakAt(r *Result, seq int64, reason string) {
	if !r.OK {
		return
	}
	*r = Result{Count: int(seq - 1), Broken: seq, Reason: reason}
}
