package ledger

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 29, 9, 30, 0, 123456789, time.UTC)

func draft(purpose string, refs ...EntryRef) Draft {
	return Draft{OwnerID: "local", AgentID: "claude-code", Client: "claude-code", SessionID: "s1", Purpose: purpose, Entries: refs, Decision: DecisionDelivered}
}

// chain builds n valid events.
func chain(t *testing.T, n int) []Event {
	t.Helper()
	var out []Event
	var head *Event
	for i := 0; i < n; i++ {
		e, err := Next(head, draft(fmt.Sprintf("p%d", i), EntryRef{ID: "E1", Version: i + 1}), fmt.Sprintf("ev%d", i), t0.Add(time.Duration(i)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
		head = &out[len(out)-1]
	}
	return out
}

// The canonical form is rebuilt by hand from spec/ledger.md: keys sorted,
// no whitespace, ts in TimeLayout, null grant_id, no hash field.
func TestHashMatchesSpecIndependently(t *testing.T) {
	e, err := Next(nil, draft("write release notes", EntryRef{ID: "E1", Version: 3}, EntryRef{ID: "E2", Version: 1}), "EV1", t0)
	if err != nil {
		t.Fatal(err)
	}
	wantCanonical := `{"agent_id":"claude-code","client":"claude-code","decision":"delivered","entries":[{"id":"E1","version":3},{"id":"E2","version":1}],` +
		`"grant_id":null,"id":"EV1","identity_verified":false,"owner_id":"local","prev_hash":"` + GenesisHash + `",` +
		`"purpose":"write release notes","seq":1,"session_id":"s1","ts":"2026-11-29T09:30:00.123Z","workspace_id":""}`
	got, err := Canonical(e)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != wantCanonical {
		t.Fatalf("canonical =\n%s\nwant\n%s", got, wantCanonical)
	}
	h := sha256.New()
	h.Write(make([]byte, 32)) // genesis prev_hash as raw bytes
	h.Write([]byte(wantCanonical))
	if want := hex.EncodeToString(h.Sum(nil)); e.Hash != want {
		t.Errorf("hash = %s, want %s", e.Hash, want)
	}
}

// M1 records have no decision or key_id. Both are omitted from their
// canonical form, so the hashes M1 wrote still verify (spec/ledger.md).
func TestM1RecordHashUnchanged(t *testing.T) {
	d := draft("write release notes", EntryRef{ID: "E1", Version: 3})
	e, err := Next(nil, d, "EV1", t0)
	if err != nil {
		t.Fatal(err)
	}
	e.Decision = "" // as stored by M1
	m1Canonical := `{"agent_id":"claude-code","client":"claude-code","entries":[{"id":"E1","version":3}],` +
		`"grant_id":null,"id":"EV1","identity_verified":false,"owner_id":"local","prev_hash":"` + GenesisHash + `",` +
		`"purpose":"write release notes","seq":1,"session_id":"s1","ts":"2026-11-29T09:30:00.123Z","workspace_id":""}`
	got, err := Canonical(e)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != m1Canonical {
		t.Fatalf("canonical =\n%s\nwant the M1 form\n%s", got, m1Canonical)
	}
	h := sha256.New()
	h.Write(make([]byte, 32))
	h.Write([]byte(m1Canonical))
	e.Hash = hex.EncodeToString(h.Sum(nil))
	if r := Verify([]Event{e}, nil); !r.OK {
		t.Fatalf("M1 record does not verify: %+v", r)
	}
}

func TestKeyIDIsHashed(t *testing.T) {
	d := draft("p")
	d.Decision, d.KeyID = DecisionPending, "K1"
	e, err := Next(nil, d, "EV1", t0)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := Canonical(e)
	if !strings.Contains(string(c), `"decision":"pending"`) || !strings.Contains(string(c), `"key_id":"K1"`) {
		t.Fatalf("canonical = %s", c)
	}
	e.KeyID = "K2"
	if r := Verify([]Event{e}, nil); r.OK {
		t.Error("changing key_id was not detected")
	}
}

func TestDraftDecisionRules(t *testing.T) {
	g := "G1"
	for name, mut := range map[string]func(*Draft){
		"missing decision":     func(d *Draft) { d.Decision = "" },
		"unknown decision":     func(d *Draft) { d.Decision = "maybe" },
		"pending with entries": func(d *Draft) { d.Decision = DecisionPending },
		"denied with a grant":  func(d *Draft) { d.Decision, d.Entries, d.GrantID = DecisionDenied, nil, &g },
	} {
		t.Run(name, func(t *testing.T) {
			d := draft("p", EntryRef{ID: "E1", Version: 1})
			mut(&d)
			if err := d.Validate(); err == nil {
				t.Error("accepted")
			}
		})
	}
	d := draft("p")
	d.Decision = DecisionDenied
	if err := d.Validate(); err != nil {
		t.Errorf("denied without entries: %v", err)
	}
}

// RFC 8785 keeps U+2028/U+2029 and HTML characters literal; encoding/json
// alone would escape them, which is why we use a JCS implementation.
func TestCanonicalStringsAreRFC8785(t *testing.T) {
	e, err := Next(nil, draft("a<b>&c d e\"f\\g\x01h€"), "EV1", t0)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Canonical(e)
	if err != nil {
		t.Fatal(err)
	}
	want := `"purpose":"a<b>&c` + " " + `d` + " " + `e\"f\\g\u0001h€"`
	if !strings.Contains(string(c), want) {
		t.Errorf("canonical = %s\nwant substring %s", c, want)
	}
}

func TestNext(t *testing.T) {
	evs := chain(t, 3)
	for i, e := range evs {
		if e.Seq != int64(i+1) {
			t.Errorf("event %d seq = %d", i, e.Seq)
		}
		if i == 0 && e.PrevHash != GenesisHash {
			t.Errorf("first prev_hash = %s", e.PrevHash)
		}
		if i > 0 && e.PrevHash != evs[i-1].Hash {
			t.Errorf("event %d prev_hash does not link", i)
		}
		if len(e.Hash) != 64 {
			t.Errorf("event %d hash = %q", i, e.Hash)
		}
	}
	if evs[0].TS.Nanosecond() != 123000000 {
		t.Errorf("ts not truncated to ms: %v", evs[0].TS)
	}
	other := draft("x")
	other.OwnerID = "someone-else"
	if _, err := Next(&evs[2], other, "id", t0); err == nil {
		t.Error("Next accepted a head from another owner")
	}
	if _, err := Next(nil, draft("x"), "", t0); err == nil {
		t.Error("Next accepted an empty id")
	}
}

func TestNilAndEmptyEntriesHashTheSame(t *testing.T) {
	a, _ := Next(nil, draft("x"), "id", t0)
	d := draft("x")
	d.Entries = []EntryRef{}
	b, _ := Next(nil, d, "id", t0)
	if a.Hash != b.Hash {
		t.Error("nil and empty entries produce different hashes")
	}
	c, _ := Canonical(a)
	if !strings.Contains(string(c), `"entries":[]`) {
		t.Errorf("canonical = %s, want entries []", c)
	}
}

func TestDraftValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Draft)
		wantErr string
	}{
		{"valid", func(*Draft) {}, ""},
		{"no owner", func(d *Draft) { d.OwnerID = "" }, "owner_id"},
		{"no agent", func(d *Draft) { d.AgentID = "" }, "agent_id"},
		{"blank purpose", func(d *Draft) { d.Purpose = " " }, "purpose is required"},
		{"long purpose", func(d *Draft) { d.Purpose = strings.Repeat("x", MaxPurposeLen+1) }, "maximum is 256"},
		{"bad entry ref", func(d *Draft) { d.Entries = []EntryRef{{ID: "E1", Version: 0}} }, "entries[0]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := draft("p")
			tt.mutate(&d)
			err := d.Validate()
			if (tt.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestEventJSONRoundTrip(t *testing.T) {
	e := chain(t, 1)[0]
	gid := "G1"
	e.GrantID = &gid
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"ts":"2026-11-29T09:30:00.123Z"`) || !strings.Contains(string(b), `"hash":"`) {
		t.Errorf("json = %s", b)
	}
	var back Event
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !back.TS.Equal(e.TS) || back.Hash != e.Hash || *back.GrantID != "G1" || len(back.Entries) != 1 {
		t.Errorf("round trip = %+v", back)
	}
}

func TestVerify(t *testing.T) {
	tests := []struct {
		name       string
		tamper     func([]Event) []Event
		expected   func([]Event) *Head
		wantOK     bool
		wantBroken int64
		wantReason string
	}{
		{name: "intact chain", tamper: func(e []Event) []Event { return e }, wantOK: true},
		{name: "empty chain", tamper: func([]Event) []Event { return nil }, wantOK: true},
		{name: "edited purpose", tamper: func(e []Event) []Event { e[2].Purpose = "innocent"; return e }, wantBroken: 3, wantReason: "event modified"},
		{name: "edited entry version", tamper: func(e []Event) []Event { e[1].Entries[0].Version = 99; return e }, wantBroken: 2, wantReason: "event modified"},
		{name: "edited agent", tamper: func(e []Event) []Event { e[0].AgentID = "codex"; return e }, wantBroken: 1, wantReason: "event modified"},
		{name: "edited timestamp", tamper: func(e []Event) []Event { e[3].TS = e[3].TS.Add(time.Hour); return e }, wantBroken: 4, wantReason: "event modified"},
		{name: "flipped identity_verified", tamper: func(e []Event) []Event { e[4].IdentityVerified = true; return e }, wantBroken: 5, wantReason: "event modified"},
		{name: "rehashed edit breaks next link", tamper: func(e []Event) []Event {
			e[1].Purpose = "innocent"
			e[1].Hash, _ = ComputeHash(e[1])
			return e
		}, wantBroken: 3, wantReason: "prev_hash"},
		{name: "removed middle event", tamper: func(e []Event) []Event { return append(e[:2], e[3:]...) }, wantBroken: 4, wantReason: "seq is 4, expected 3"},
		{name: "removed first event", tamper: func(e []Event) []Event { return e[1:] }, wantBroken: 2, wantReason: "expected 1"},
		{name: "reordered events", tamper: func(e []Event) []Event { e[1], e[2] = e[2], e[1]; return e }, wantBroken: 3, wantReason: "expected 2"},
		{name: "renumbered after removal", tamper: func(e []Event) []Event {
			e = append(e[:2], e[3:]...)
			for i := range e {
				e[i].Seq = int64(i + 1)
			}
			return e
		}, wantBroken: 3, wantReason: "prev_hash"},
		{name: "inserted forged event", tamper: func(e []Event) []Event {
			forged, _ := Next(&e[1], draft("forged"), "forged", t0)
			return append(e[:2], append([]Event{forged}, e[2:]...)...)
		}, wantBroken: 3, wantReason: "seq is 3, expected 4"},
		{name: "event from another owner", tamper: func(e []Event) []Event { e[1].OwnerID = "x"; return e }, wantBroken: 2, wantReason: "belongs to owner"},
		{name: "malformed prev_hash", tamper: func(e []Event) []Event { e[0].PrevHash = "zz"; return e }, wantBroken: 1, wantReason: "prev_hash"},
		{name: "truncated tail is invisible without a recorded head", tamper: func(e []Event) []Event { return e[:3] }, wantOK: true},
		{name: "truncated tail detected against recorded head",
			tamper:   func(e []Event) []Event { return e[:3] },
			expected: func(e []Event) *Head { return &Head{Seq: 5, Hash: e[4].Hash} }, wantBroken: 4, wantReason: "events removed"},
		{name: "recorded head matches", tamper: func(e []Event) []Event { return e },
			expected: func(e []Event) *Head { return &Head{Seq: 3, Hash: e[2].Hash} }, wantOK: true},
		{name: "whole chain rewritten from genesis detected against recorded head",
			tamper: func(e []Event) []Event {
				var out []Event
				var head *Event
				for i := range e {
					n, _ := Next(head, draft("rewritten"), e[i].ID, e[i].TS)
					out = append(out, n)
					head = &out[len(out)-1]
				}
				return out
			},
			expected: func(e []Event) *Head { return &Head{Seq: 5, Hash: e[4].Hash} }, wantBroken: 5, wantReason: "chain rewritten"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			orig := chain(t, 5)
			var exp *Head
			if tt.expected != nil {
				exp = tt.expected(orig)
			}
			got := Verify(tt.tamper(chain(t, 5)), exp)
			if got.OK != tt.wantOK {
				t.Fatalf("OK = %v, want %v (%+v)", got.OK, tt.wantOK, got)
			}
			if tt.wantOK {
				return
			}
			if got.Broken != tt.wantBroken || !strings.Contains(got.Reason, tt.wantReason) {
				t.Errorf("broken = %d %q, want %d %q", got.Broken, got.Reason, tt.wantBroken, tt.wantReason)
			}
		})
	}
}

func TestVerifyReportsHead(t *testing.T) {
	evs := chain(t, 4)
	r := Verify(evs, nil)
	if !r.OK || r.Count != 4 || r.Head == nil || r.Head.Seq != 4 || r.Head.Hash != evs[3].Hash {
		t.Errorf("result = %+v", r)
	}
}

func checkDraft(outcome Outcome, errs int) Draft {
	g := "G1"
	return Draft{OwnerID: "local", AgentID: "claude-code", Purpose: "check_outcome", Kind: KindCheck, KeyID: "K1", GrantID: &g,
		IdentityVerified: true, Entries: []EntryRef{{ID: "E1", Version: 2}}, Outcome: outcome, ErrorCount: &errs}
}

func TestCheckRecords(t *testing.T) {
	e, err := Next(nil, checkDraft(OutcomePass, 0), "EV1", t0)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := Canonical(e)
	for _, want := range []string{`"kind":"check"`, `"outcome":"pass"`, `"error_count":0`} {
		if !strings.Contains(string(c), want) {
			t.Errorf("canonical %s lacks %s", c, want)
		}
	}
	if strings.Contains(string(c), `"decision"`) {
		t.Errorf("check record has a decision: %s", c)
	}
	// Reads keep their M2 canonical form: no kind, outcome or error count.
	r, _ := Next(nil, draft("p"), "EV2", t0)
	if rc, _ := Canonical(r); strings.Contains(string(rc), "kind") || strings.Contains(string(rc), "error_count") {
		t.Errorf("read canonical = %s", rc)
	}
	// Tampering with the outcome is detected.
	e.Outcome = OutcomeFail
	if res := Verify([]Event{e}, nil); res.OK {
		t.Error("changed outcome not detected")
	}

	for name, mut := range map[string]func(*Draft){
		"decision on a check": func(d *Draft) { d.Decision = DecisionDelivered },
		"no expectation":      func(d *Draft) { d.Entries = nil },
		"two expectations":    func(d *Draft) { d.Entries = append(d.Entries, EntryRef{ID: "E2", Version: 1}) },
		"no grant":            func(d *Draft) { d.GrantID = nil },
		"no key":              func(d *Draft) { d.KeyID = "" },
		"no error count":      func(d *Draft) { d.ErrorCount = nil },
		"pass with errors":    func(d *Draft) { n := 2; d.ErrorCount = &n },
		"unknown outcome":     func(d *Draft) { d.Outcome = "maybe" },
		"unknown kind":        func(d *Draft) { d.Kind = "write" },
		"outcome on a read":   func(d *Draft) { d.Kind, d.Decision = "", DecisionDelivered },
	} {
		t.Run(name, func(t *testing.T) {
			d := checkDraft(OutcomePass, 0)
			mut(&d)
			if err := d.Validate(); err == nil {
				t.Error("accepted")
			}
		})
	}
	if err := checkDraft(OutcomeFail, 3).Validate(); err != nil {
		t.Errorf("failed check: %v", err)
	}
}

func exportDraft() Draft {
	return Draft{OwnerID: "local", AgentID: OwnerAgent, Client: ClientCLI, Purpose: "export", Kind: KindExport}
}

func TestExportRecords(t *testing.T) {
	head, _ := Next(nil, draft("p"), "EV1", t0)
	e, err := Next(&head, exportDraft(), "EV2", t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	c, _ := Canonical(e)
	for _, want := range []string{`"kind":"export"`, `"agent_id":"@owner"`, `"purpose":"export"`, `"entries":[]`, `"grant_id":null`} {
		if !strings.Contains(string(c), want) {
			t.Errorf("canonical %s lacks %s", c, want)
		}
	}
	for _, not := range []string{`"decision"`, `"key_id"`, `"outcome"`} {
		if strings.Contains(string(c), not) {
			t.Errorf("export record has %s: %s", not, c)
		}
	}
	if r := Verify([]Event{head, e}, nil); !r.OK {
		t.Errorf("verify: %+v", r)
	}
	if !KindExport.OwnerEvent() || KindCheck.OwnerEvent() || Kind("").OwnerEvent() {
		t.Error("OwnerEvent")
	}
	if err := exportDraft().Validate(); err != nil {
		t.Errorf("valid export: %v", err)
	}
	rest := exportDraft()
	rest.Client = ClientREST
	if err := rest.Validate(); err != nil {
		t.Errorf("rest export: %v", err)
	}

	grant := "G1"
	for name, mut := range map[string]func(*Draft){
		"agent id":       func(d *Draft) { d.AgentID = "claude-code" },
		"decision":       func(d *Draft) { d.Decision = DecisionDelivered },
		"key":            func(d *Draft) { d.KeyID = "K1" },
		"grant":          func(d *Draft) { d.GrantID = &grant },
		"verified":       func(d *Draft) { d.IdentityVerified = true },
		"entries":        func(d *Draft) { d.Entries = []EntryRef{{ID: "E1", Version: 1}} },
		"purpose":        func(d *Draft) { d.Purpose = "backup" },
		"client":         func(d *Draft) { d.Client = "claude-code" },
		"session":        func(d *Draft) { d.SessionID = "s1" },
		"workspace":      func(d *Draft) { d.WorkspaceID = "w1" },
		"outcome":        func(d *Draft) { d.Outcome = OutcomePass },
		"read as @owner": func(d *Draft) { d.Kind, d.Decision, d.Client = "", DecisionDelivered, "x" },
	} {
		t.Run(name, func(t *testing.T) {
			d := exportDraft()
			mut(&d)
			if err := d.Validate(); err == nil {
				t.Error("accepted")
			}
		})
	}
}

func TestForgetRecords(t *testing.T) {
	d := Draft{OwnerID: "local", AgentID: OwnerAgent, Client: ClientREST, Purpose: "forget", Kind: KindForget,
		Entries: []EntryRef{{ID: "E1", Version: 3}}}
	e, err := Next(nil, d, "EV1", t0)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := Canonical(e)
	for _, want := range []string{`"kind":"forget"`, `"entries":[{"id":"E1","version":3}]`, `"agent_id":"@owner"`} {
		if !strings.Contains(string(c), want) {
			t.Errorf("canonical %s lacks %s", c, want)
		}
	}
	if !KindForget.OwnerEvent() {
		t.Error("forget is an owner event")
	}
	for name, mut := range map[string]func(*Draft){
		"no entry":    func(d *Draft) { d.Entries = nil },
		"two entries": func(d *Draft) { d.Entries = append(d.Entries, EntryRef{ID: "E2", Version: 1}) },
		"purpose":     func(d *Draft) { d.Purpose = "export" },
		"agent":       func(d *Draft) { d.AgentID = "claude-code" },
		"decision":    func(d *Draft) { d.Decision = DecisionDelivered },
	} {
		t.Run(name, func(t *testing.T) {
			bad := d
			bad.Entries = append([]EntryRef{}, d.Entries...)
			mut(&bad)
			if err := bad.Validate(); err == nil {
				t.Error("accepted")
			}
		})
	}
}

func TestImportRecords(t *testing.T) {
	h := &ImportHead{OwnerID: "local", Seq: 7, Hash: strings.Repeat("ab", 32)}
	d := Draft{OwnerID: "user:x", AgentID: OwnerAgent, Client: ClientREST, Purpose: "import", Kind: KindImport, ImportHead: h}
	e, err := Next(nil, d, "EV1", t0)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := Canonical(e)
	if want := `"import_head":{"hash":"` + h.Hash + `","owner_id":"local","seq":7}`; !strings.Contains(string(c), want) {
		t.Errorf("canonical %s lacks %s", c, want)
	}
	if r := Verify([]Event{e}, nil); !r.OK {
		t.Errorf("import record does not verify: %+v", r)
	}
	// An import of an empty chain has no import_head.
	empty := d
	empty.ImportHead = nil
	if err := empty.Validate(); err != nil {
		t.Errorf("import without head: %v", err)
	}
	for name, mut := range map[string]func(*Draft){
		"entries":        func(d *Draft) { d.Entries = []EntryRef{{ID: "E1", Version: 1}} },
		"head on export": func(d *Draft) { d.Kind, d.Purpose = KindExport, "export" },
		"head on a read": func(d *Draft) { d.Kind, d.AgentID, d.Decision = "", "codex", DecisionDelivered },
		"short hash":     func(d *Draft) { d.ImportHead = &ImportHead{OwnerID: "local", Seq: 1, Hash: "ab"} },
		"seq 0":          func(d *Draft) { d.ImportHead = &ImportHead{OwnerID: "local", Seq: 0, Hash: h.Hash} },
	} {
		t.Run(name, func(t *testing.T) {
			bad := d
			mut(&bad)
			if err := bad.Validate(); err == nil {
				t.Error("accepted")
			}
		})
	}
}

// withheld (ADR-0022) is in the hashed form when set, sorted like every
// other key, and absent otherwise, so earlier hashes are unchanged.
func TestWithheldIsHashed(t *testing.T) {
	d := draft("plan the week", EntryRef{ID: "E1", Version: 3})
	d.Withheld = []Withheld{{Category: "context", Scope: "user", Entries: []EntryRef{{ID: "E2", Version: 1}}, Reason: "Health data stays with HR."}}
	e, err := Next(nil, d, "EV1", t0)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"agent_id":"claude-code","client":"claude-code","decision":"delivered","entries":[{"id":"E1","version":3}],` +
		`"grant_id":null,"id":"EV1","identity_verified":false,"owner_id":"local","prev_hash":"` + GenesisHash + `",` +
		`"purpose":"plan the week","seq":1,"session_id":"s1","ts":"2026-11-29T09:30:00.123Z",` +
		`"withheld":[{"category":"context","entries":[{"id":"E2","version":1}],"reason":"Health data stays with HR.","scope":"user"}],"workspace_id":""}`
	got, err := Canonical(e)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("canonical =\n%s\nwant\n%s", got, want)
	}
	e.Withheld[0].Reason = "Allowed."
	if r := Verify([]Event{e}, nil); r.OK {
		t.Error("changing a withheld reason was not detected")
	}
	plain, _ := Next(nil, draft("plan the week"), "EV1", t0)
	if c, _ := Canonical(plain); strings.Contains(string(c), "withheld") {
		t.Errorf("a read without a policy decision point hashes withheld: %s", c)
	}
}

func TestDraftWithheldRules(t *testing.T) {
	w := func() Withheld {
		return Withheld{Category: "context", Scope: "user", Entries: []EntryRef{{ID: "E2", Version: 1}}, Reason: "No."}
	}
	for name, mut := range map[string]func(*Draft){
		"no category":  func(d *Draft) { x := w(); x.Category = ""; d.Withheld = []Withheld{x} },
		"no scope":     func(d *Draft) { x := w(); x.Scope = ""; d.Withheld = []Withheld{x} },
		"no entries":   func(d *Draft) { x := w(); x.Entries = nil; d.Withheld = []Withheld{x} },
		"bad entry":    func(d *Draft) { x := w(); x.Entries[0].Version = 0; d.Withheld = []Withheld{x} },
		"no reason":    func(d *Draft) { x := w(); x.Reason = " "; d.Withheld = []Withheld{x} },
		"long reason":  func(d *Draft) { x := w(); x.Reason = strings.Repeat("x", 257); d.Withheld = []Withheld{x} },
		"on a pending": func(d *Draft) { d.Decision, d.Entries, d.Withheld = DecisionPending, nil, []Withheld{w()} },
		"on a check":   func(d *Draft) { d.Kind, d.Decision, d.Withheld = KindCheck, "", []Withheld{w()} },
		"on an owner event": func(d *Draft) {
			d.Kind, d.AgentID, d.Decision, d.Entries, d.Purpose, d.Client, d.SessionID = KindExport, OwnerAgent, "", nil, "export", ClientREST, ""
			d.Withheld = []Withheld{w()}
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := draft("p", EntryRef{ID: "E1", Version: 1})
			mut(&d)
			if err := d.Validate(); err == nil {
				t.Error("accepted")
			}
		})
	}
	for _, dec := range []Decision{DecisionDelivered, DecisionDenied} {
		d := draft("p")
		d.Decision, d.Withheld = dec, []Withheld{w()}
		if err := d.Validate(); err != nil {
			t.Errorf("%s with withheld: %v", dec, err)
		}
	}
}
