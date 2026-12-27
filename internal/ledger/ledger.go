// Package ledger defines access events and the per-owner hash chain that
// makes the access ledger tamper-evident. It does no I/O: the store
// appends events atomically, this package decides what an event's seq,
// prev_hash and hash must be, and verifies a chain.
//
// Normative references: spec/ledger.md, docs/adr/ADR-0004.
package ledger

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gowebpki/jcs"
)

// GenesisHash is prev_hash of the first event in every chain.
var GenesisHash = strings.Repeat("0", 64)

// TimeLayout is the ledger timestamp format: UTC, millisecond precision.
const TimeLayout = "2006-01-02T15:04:05.000Z"

// MaxPurposeLen is the maximum length of a stated purpose, in characters.
const MaxPurposeLen = 256

// Decision is the outcome of a resolve (spec/access.md). M1 records have
// none; they were all deliveries.
type Decision string

const (
	DecisionDelivered Decision = "delivered"
	DecisionPending   Decision = "pending"
	DecisionDenied    Decision = "denied"
)

// Valid reports whether d is a known decision. The empty decision is
// valid only on records written before M2.
func (d Decision) Valid() bool {
	switch d {
	case DecisionDelivered, DecisionPending, DecisionDenied:
		return true
	}
	return false
}

// Kind distinguishes record types. The empty kind is a read (ADR-0012).
type Kind string

// KindCheck marks a check_outcome record.
const KindCheck Kind = "check"

// KindExport marks an owner event: the owner exported their data
// (ADR-0017, spec/export.md).
const KindExport Kind = "export"

// KindForget marks an owner event: the owner removed an entry and every
// version of it for good (ADR-0017).
const KindForget Kind = "forget"

// KindImport marks an owner event: the owner imported an export into an
// empty profile (ADR-0017). ImportHead links the imported chain.
const KindImport Kind = "import"

// ImportHead names the head of an imported chain in an import record.
type ImportHead struct {
	OwnerID string `json:"owner_id"`
	Seq     int64  `json:"seq"`
	Hash    string `json:"hash"`
}

// OwnerAgent is the agent_id of owner events. No agent id can take this
// value: profile.ValidID has no "@".
const OwnerAgent = "@owner"

// Owner client names: the REST API (and the web UI), or the CLI on the
// database.
const (
	ClientREST = "rest"
	ClientCLI  = "cli"
)

// OwnerEvent reports whether k is a kind the owner causes, not an agent.
func (k Kind) OwnerEvent() bool { return k == KindExport || k == KindForget || k == KindImport }

// Outcome of a check record.
type Outcome string

const (
	OutcomePass Outcome = "pass"
	OutcomeFail Outcome = "fail"
)

// EntryRef identifies one delivered entry version.
type EntryRef struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}

// MaxWithheldReasonLen is the maximum length of a withheld reason.
const MaxWithheldReasonLen = 256

// Withheld is what a policy decision point kept back from a read, for
// one category and scope (ADR-0022): the entries the grant allowed and
// the reason. Reads without a policy decision point never have it.
type Withheld struct {
	Category string     `json:"category"`
	Scope    string     `json:"scope"`
	Entries  []EntryRef `json:"entries"`
	Reason   string     `json:"reason"`
}

// Draft is what a caller supplies to record a resolve. The store adds id,
// seq, ts and the chain fields.
type Draft struct {
	OwnerID          string
	AgentID          string
	IdentityVerified bool
	Client           string
	SessionID        string
	WorkspaceID      string
	Purpose          string
	Entries          []EntryRef
	GrantID          *string
	Decision         Decision // required for reads; empty for checks
	KeyID            string   // the client key used, if known
	// Checks only (ADR-0012).
	Kind       Kind
	Outcome    Outcome
	ErrorCount *int
	// Import records only: the imported chain's head, if it had records.
	ImportHead *ImportHead
	// Reads only: what a policy decision point withheld (ADR-0022).
	Withheld []Withheld
}

// Validate checks a draft before it is appended.
func (d Draft) Validate() error {
	var p []string
	if d.OwnerID == "" {
		p = append(p, "owner_id is required")
	}
	if d.AgentID == "" {
		p = append(p, "agent_id is required")
	}
	if strings.TrimSpace(d.Purpose) == "" {
		p = append(p, "purpose is required")
	} else if n := utf8.RuneCountInString(d.Purpose); n > MaxPurposeLen {
		p = append(p, fmt.Sprintf("purpose is %d characters, maximum is %d", n, MaxPurposeLen))
	}
	if d.Kind.OwnerEvent() != (d.AgentID == OwnerAgent) {
		p = append(p, fmt.Sprintf("agent_id %q is only for owner events", OwnerAgent))
	}
	if h := d.ImportHead; h != nil {
		switch {
		case d.Kind != KindImport:
			p = append(p, "only an import record has an import_head")
		case h.OwnerID == "" || h.Seq < 1 || len(h.Hash) != 64:
			p = append(p, "import_head needs owner_id, a seq from 1 and a 64-character hash")
		}
	}
	switch d.Kind {
	case KindExport, KindForget, KindImport:
		switch {
		case d.Decision != "" || d.KeyID != "" || d.GrantID != nil || d.IdentityVerified:
			p = append(p, "an owner event has no decision, key, grant or verified identity")
		case d.Outcome != "" || d.ErrorCount != nil:
			p = append(p, "only a check record has an outcome or error count")
		case d.Kind != KindForget && len(d.Entries) != 0:
			p = append(p, fmt.Sprintf("an %s record lists no entries", d.Kind))
		case d.Kind == KindForget && len(d.Entries) != 1:
			p = append(p, "a forget record names exactly the forgotten entry")
		case d.Purpose != string(d.Kind):
			p = append(p, fmt.Sprintf("an owner event's purpose is its kind, %q", d.Kind))
		case d.Client != ClientREST && d.Client != ClientCLI:
			p = append(p, fmt.Sprintf("an owner event's client is %q or %q", ClientREST, ClientCLI))
		case d.SessionID != "" || d.WorkspaceID != "":
			p = append(p, "an owner event has no session or workspace")
		}
	case "":
		if !d.Decision.Valid() {
			p = append(p, fmt.Sprintf("decision %q is not delivered, pending or denied", d.Decision))
		} else if d.Decision != DecisionDelivered && (len(d.Entries) > 0 || d.GrantID != nil) {
			p = append(p, "only a delivered record may list entries or a grant")
		}
		if d.Outcome != "" || d.ErrorCount != nil {
			p = append(p, "only a check record has an outcome or error count")
		}
		if len(d.Withheld) > 0 && d.Decision == DecisionPending {
			p = append(p, "a pending record withholds nothing")
		}
		for i, w := range d.Withheld {
			switch {
			case w.Category == "" || w.Scope == "":
				p = append(p, fmt.Sprintf("withheld[%d] needs a category and a scope", i))
			case len(w.Entries) == 0:
				p = append(p, fmt.Sprintf("withheld[%d] names no entries", i))
			case strings.TrimSpace(w.Reason) == "" || utf8.RuneCountInString(w.Reason) > MaxWithheldReasonLen:
				p = append(p, fmt.Sprintf("withheld[%d] needs a reason of at most %d characters", i, MaxWithheldReasonLen))
			}
			for j, r := range w.Entries {
				if r.ID == "" || r.Version < 1 {
					p = append(p, fmt.Sprintf("withheld[%d].entries[%d] needs an id and a version >= 1", i, j))
				}
			}
		}
	case KindCheck:
		switch {
		case d.Decision != "":
			p = append(p, "a check record has no decision")
		case len(d.Entries) != 1:
			p = append(p, "a check record names exactly one expectation")
		case d.GrantID == nil || d.KeyID == "":
			p = append(p, "a check record needs the grant and key used")
		case d.ErrorCount == nil || *d.ErrorCount < 0:
			p = append(p, "a check record needs an error count >= 0")
		case d.Outcome == OutcomePass && *d.ErrorCount != 0, d.Outcome == OutcomeFail && *d.ErrorCount == 0:
			p = append(p, "outcome and error count disagree")
		case d.Outcome != OutcomePass && d.Outcome != OutcomeFail:
			p = append(p, fmt.Sprintf("outcome %q is not pass or fail", d.Outcome))
		}
	default:
		p = append(p, fmt.Sprintf("unknown record kind %q", d.Kind))
	}
	if d.Kind != "" && len(d.Withheld) > 0 {
		p = append(p, "only a read record has withheld entries")
	}
	for i, r := range d.Entries {
		if r.ID == "" || r.Version < 1 {
			p = append(p, fmt.Sprintf("entries[%d] needs an id and a version >= 1", i))
		}
	}
	if len(p) > 0 {
		return fmt.Errorf("invalid access event: %s", strings.Join(p, "; "))
	}
	return nil
}

// Event is one access event as stored and exported.
type Event struct {
	ID               string      `json:"id"`
	OwnerID          string      `json:"owner_id"`
	Seq              int64       `json:"seq"`
	TS               time.Time   `json:"-"`
	AgentID          string      `json:"agent_id"`
	IdentityVerified bool        `json:"identity_verified"`
	Client           string      `json:"client"`
	SessionID        string      `json:"session_id"`
	WorkspaceID      string      `json:"workspace_id"`
	Purpose          string      `json:"purpose"`
	Entries          []EntryRef  `json:"entries"`
	GrantID          *string     `json:"grant_id"`
	Decision         Decision    `json:"decision,omitempty"` // omitted on M1 records, so their hashes are unchanged
	KeyID            string      `json:"key_id,omitempty"`
	Kind             Kind        `json:"kind,omitempty"` // omitted on reads (ADR-0012)
	Outcome          Outcome     `json:"outcome,omitempty"`
	ErrorCount       *int        `json:"error_count,omitempty"`
	ImportHead       *ImportHead `json:"import_head,omitempty"` // import records only (ADR-0017)
	Withheld         []Withheld  `json:"withheld,omitempty"`    // reads with a policy decision point only (ADR-0022)
	PrevHash         string      `json:"prev_hash"`
	Hash             string      `json:"hash"`
}

// MarshalJSON writes ts in TimeLayout so the JSON form matches the hashed form.
func (e Event) MarshalJSON() ([]byte, error) {
	type plain Event
	return json.Marshal(struct {
		plain
		TS string `json:"ts"`
	}{plain(e.normalized()), e.TS.UTC().Format(TimeLayout)})
}

// UnmarshalJSON reads the form MarshalJSON writes.
func (e *Event) UnmarshalJSON(b []byte) error {
	type plain Event
	var aux struct {
		plain
		TS string `json:"ts"`
	}
	if err := json.Unmarshal(b, &aux); err != nil {
		return err
	}
	ts, err := time.Parse(TimeLayout, aux.TS)
	if err != nil {
		return fmt.Errorf("ledger: ts: %w", err)
	}
	*e = Event(aux.plain)
	e.TS = ts
	return nil
}

// normalized returns e with a non-nil Entries slice, so an event with no
// entries always hashes as [] rather than null.
func (e Event) normalized() Event {
	if e.Entries == nil {
		e.Entries = []EntryRef{}
	}
	return e
}

// Head identifies the last event of a chain; record it externally to
// detect truncation later (ADR-0004).
type Head struct {
	Seq  int64  `json:"seq"`
	Hash string `json:"hash"`
}

// Next builds the event that follows head (nil for an empty chain). id and
// ts come from the store; ts is truncated to millisecond precision.
func Next(head *Event, d Draft, id string, ts time.Time) (Event, error) {
	if err := d.Validate(); err != nil {
		return Event{}, err
	}
	if id == "" {
		return Event{}, errors.New("ledger: empty event id")
	}
	e := Event{
		ID:               id,
		OwnerID:          d.OwnerID,
		Seq:              1,
		TS:               ts.UTC().Truncate(time.Millisecond),
		AgentID:          d.AgentID,
		IdentityVerified: d.IdentityVerified,
		Client:           d.Client,
		SessionID:        d.SessionID,
		WorkspaceID:      d.WorkspaceID,
		Purpose:          d.Purpose,
		Entries:          append([]EntryRef{}, d.Entries...),
		GrantID:          d.GrantID,
		Decision:         d.Decision,
		KeyID:            d.KeyID,
		Kind:             d.Kind,
		Outcome:          d.Outcome,
		ErrorCount:       d.ErrorCount,
		ImportHead:       d.ImportHead,
		Withheld:         d.Withheld,
		PrevHash:         GenesisHash,
	}
	if head != nil {
		if head.OwnerID != d.OwnerID {
			return Event{}, fmt.Errorf("ledger: head belongs to owner %q, draft to %q", head.OwnerID, d.OwnerID)
		}
		e.Seq = head.Seq + 1
		e.PrevHash = head.Hash
	}
	h, err := ComputeHash(e)
	if err != nil {
		return Event{}, err
	}
	e.Hash = h
	return e, nil
}

// Canonical returns JCS(event without hash), the bytes that are hashed.
func Canonical(e Event) ([]byte, error) {
	b, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	delete(m, "hash")
	b, err = json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return jcs.Transform(b)
}

// ComputeHash returns lower_hex(SHA-256(raw(prev_hash) || Canonical(e))).
func ComputeHash(e Event) (string, error) {
	prev, err := hex.DecodeString(e.PrevHash)
	if err != nil || len(prev) != sha256.Size {
		return "", fmt.Errorf("ledger: prev_hash %q is not 64 hex characters", e.PrevHash)
	}
	c, err := Canonical(e)
	if err != nil {
		return "", fmt.Errorf("ledger: canonicalize: %w", err)
	}
	h := sha256.New()
	h.Write(prev)
	h.Write(c)
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Result is the outcome of Verify.
type Result struct {
	OK     bool   `json:"ok"`
	Count  int    `json:"count"`
	Head   *Head  `json:"head,omitempty"`       // last event, when the chain is intact and non-empty
	Broken int64  `json:"broken_seq,omitempty"` // seq at which verification failed (0: before the first event)
	Reason string `json:"reason,omitempty"`
}

// Verify checks one owner's events, which must be given in stored order
// (ascending seq). If expected is non-nil, the chain must also contain an
// event at expected.Seq with expected.Hash; this detects truncation and
// wholesale rewrites since that head was recorded.
func Verify(events []Event, expected *Head) Result {
	prevHash := GenesisHash
	var owner string
	for i, e := range events {
		fail := func(reason string, args ...any) Result {
			return Result{Count: i, Broken: e.Seq, Reason: fmt.Sprintf(reason, args...)}
		}
		if i == 0 {
			owner = e.OwnerID
		} else if e.OwnerID != owner {
			return fail("event %s belongs to owner %q, chain to %q", e.ID, e.OwnerID, owner)
		}
		if want := int64(i + 1); e.Seq != want {
			return fail("seq is %d, expected %d (event missing, inserted or reordered)", e.Seq, want)
		}
		if e.PrevHash != prevHash {
			return fail("prev_hash does not match the hash of seq %d", e.Seq-1)
		}
		h, err := ComputeHash(e)
		if err != nil {
			return fail("%v", err)
		}
		if !bytes.Equal([]byte(h), []byte(e.Hash)) {
			return fail("hash does not match the event's content (event modified)")
		}
		if expected != nil && e.Seq == expected.Seq && e.Hash != expected.Hash {
			return fail("hash differs from the recorded head (chain rewritten)")
		}
		prevHash = e.Hash
	}
	if expected != nil && int64(len(events)) < expected.Seq {
		return Result{Count: len(events), Broken: int64(len(events)) + 1,
			Reason: fmt.Sprintf("chain ends at seq %d but the recorded head is seq %d (events removed)", len(events), expected.Seq)}
	}
	r := Result{OK: true, Count: len(events)}
	if n := len(events); n > 0 {
		r.Head = &Head{Seq: events[n-1].Seq, Hash: events[n-1].Hash}
	}
	return r
}
