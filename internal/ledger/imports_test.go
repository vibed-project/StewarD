package ledger

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// ownerChain builds a valid chain for owner: reads reads, then one
// import record per head (nil: an import of an empty chain).
func ownerChain(t *testing.T, owner string, reads int, imports ...*ImportHead) []Event {
	t.Helper()
	var out []Event
	add := func(d Draft) {
		var head *Event
		if len(out) > 0 {
			head = &out[len(out)-1]
		}
		e, err := Next(head, d, fmt.Sprintf("%s-%d", owner, len(out)), t0.Add(time.Duration(len(out))*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	for i := 0; i < reads; i++ {
		d := draft(fmt.Sprintf("p%d", i), EntryRef{ID: "E1", Version: 1})
		d.OwnerID = owner
		add(d)
	}
	for _, h := range imports {
		add(Draft{OwnerID: owner, AgentID: OwnerAgent, Client: ClientCLI, Purpose: "import", Kind: KindImport, ImportHead: h})
	}
	return out
}

func headOf(c Chain) *ImportHead {
	e := c.Events[len(c.Events)-1]
	return &ImportHead{OwnerID: c.OwnerID, Seq: e.Seq, Hash: e.Hash}
}

func TestVerifyAll(t *testing.T) {
	// a was imported by b, b by the owner c: the import of b's export
	// brought a along.
	a := Chain{OwnerID: "local", Events: ownerChain(t, "local", 2)}
	b := Chain{OwnerID: "user:b", Events: ownerChain(t, "user:b", 1, headOf(a))}
	own := ownerChain(t, "user:c", 1, headOf(b))
	stranger := Chain{OwnerID: "user:d", Events: ownerChain(t, "user:d", 1)}
	empty := Chain{OwnerID: "user:e"}

	tampered := append([]Event(nil), own...)
	tampered[0].Purpose = "changed"
	relabelled := Chain{OwnerID: "user:x", Events: b.Events}

	type want struct {
		ok     bool
		broken int64
		reason string
	}
	ok := want{ok: true}
	for _, tc := range []struct {
		name     string
		own      []Event
		imported []Chain
		ownWant  want
		impWant  []want
	}{
		{"linked", own, []Chain{a, b}, ok, []want{ok, ok}},
		{"order does not matter", own, []Chain{b, a}, ok, []want{ok, ok}},
		{"no imports", ownerChain(t, "user:c", 2), nil, ok, nil},
		{"import of an empty chain", ownerChain(t, "user:c", 1, nil), []Chain{empty}, ok, []want{ok}},
		{"the chain a record names is missing", own, []Chain{b}, ok,
			[]want{{broken: 2, reason: "no imported chain ends there"}}},
		{"own record names nothing", own, nil, want{broken: 2, reason: "no imported chain ends there"}, nil},
		{"a chain no record names", own, []Chain{a, b, stranger}, ok,
			[]want{ok, ok, {broken: 1, reason: "no import record names"}}},
		{"a chain twice", own, []Chain{a, a, b}, ok,
			[]want{{broken: 2, reason: "no import record names"}, {broken: 2, reason: "no import record names"},
				{broken: 2, reason: "2 imported chains share"}}},
		{"a broken chain keeps its first failure", tampered, []Chain{a, b}, want{broken: 1, reason: "event modified"}, []want{ok, ok}},
		{"records of another owner", own, []Chain{a, relabelled}, want{broken: 2, reason: "no imported chain ends there"},
			[]want{ok, {broken: 1, reason: `belongs to "user:b", the chain to "user:x"`}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := func(what string, r Result, w want) {
				t.Helper()
				if r.OK != w.ok || r.Broken != w.broken || !strings.Contains(r.Reason, w.reason) ||
					(!r.OK && r.Count != int(r.Broken-1)) {
					t.Errorf("%s: got %+v, want %+v", what, r, w)
				}
			}
			ownRes, impRes := VerifyAll(tc.own, nil, tc.imported)
			check("own", ownRes, tc.ownWant)
			if len(impRes) != len(tc.impWant) {
				t.Fatalf("%d imported results, want %d", len(impRes), len(tc.impWant))
			}
			for i := range impRes {
				check(fmt.Sprintf("imported[%d]", i), impRes[i], tc.impWant[i])
			}
		})
	}
}

// A recorded head still applies to the own chain.
func TestVerifyAllRecordedHead(t *testing.T) {
	own := ownerChain(t, "user:c", 2)
	r, _ := VerifyAll(own, &Head{Seq: 3, Hash: strings.Repeat("0", 64)}, nil)
	if r.OK || r.Broken != 3 {
		t.Errorf("missing recorded head not detected: %+v", r)
	}
	r, _ = VerifyAll(own, &Head{Seq: 2, Hash: own[1].Hash}, nil)
	if !r.OK || r.Head == nil || r.Head.Seq != 2 {
		t.Errorf("recorded head: %+v", r)
	}
}
