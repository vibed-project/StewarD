package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/ledger"
	"github.com/vibed-project/StewarD/internal/store"
)

const eventColumns = `id, owner_id, seq, ts, agent_id, identity_verified, client, session_id, workspace_id, purpose, entries, grant_id, decision, key_id, kind, outcome, error_count, prev_hash, hash, import_head, withheld`

func (s *Store) ListEvents(ctx context.Context, ownerID string, f store.LedgerFilter) ([]ledger.Event, error) {
	return s.reader().ListEvents(ctx, ownerID, f)
}

func (s *Store) HeadEvent(ctx context.Context, ownerID string) (*ledger.Event, error) {
	return s.reader().HeadEvent(ctx, ownerID)
}

func (s *Store) AppendEvent(ctx context.Context, d ledger.Draft) (out ledger.Event, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.AppendEvent(ctx, d); return err })
	return out, err
}

func (t *tx) ListEvents(ctx context.Context, ownerID string, f store.LedgerFilter) ([]ledger.Event, error) {
	query := `SELECT ` + eventColumns + ` FROM access_events WHERE owner_id = ?`
	args := []any{ownerID}
	if f.AgentID != "" {
		query += ` AND agent_id = ?`
		args = append(args, f.AgentID)
	}
	if f.EntryID != "" {
		query += ` AND EXISTS (SELECT 1 FROM json_each(access_events.entries) WHERE json_extract(json_each.value, '$.id') = ?)`
		args = append(args, f.EntryID)
	}
	if !f.From.IsZero() {
		query += ` AND ts >= ?`
		args = append(args, formatTime(f.From))
	}
	if !f.To.IsZero() {
		query += ` AND ts < ?`
		args = append(args, formatTime(f.To))
	}
	query += ` ORDER BY seq`
	rows, err := t.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list events: %w", err)
	}
	defer rows.Close()
	out := []ledger.Event{}
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (t *tx) HeadEvent(ctx context.Context, ownerID string) (*ledger.Event, error) {
	row := t.q.QueryRowContext(ctx, `SELECT `+eventColumns+` FROM access_events WHERE owner_id = ? ORDER BY seq DESC LIMIT 1`, ownerID)
	e, err := scanEvent(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

// AppendEvent reads the head and inserts its successor in the caller's
// write transaction; BEGIN IMMEDIATE means no other writer can append
// between the two, and UNIQUE(owner_id, seq) is the backstop.
func (t *tx) AppendEvent(ctx context.Context, d ledger.Draft) (ledger.Event, error) {
	head, err := t.HeadEvent(ctx, d.OwnerID)
	if err != nil {
		return ledger.Event{}, err
	}
	e, err := ledger.Next(head, d, ulid.Make().String(), t.now())
	if err != nil {
		return ledger.Event{}, err
	}
	entries, err := json.Marshal(e.Entries)
	if err != nil {
		return ledger.Event{}, err
	}
	var grant any
	if e.GrantID != nil {
		grant = *e.GrantID
	}
	var decision, keyID any
	if e.Decision != "" {
		decision = string(e.Decision)
	}
	if e.KeyID != "" {
		keyID = e.KeyID
	}
	var kind, outcomeV, errCount any
	if e.Kind != "" {
		kind = string(e.Kind)
	}
	if e.Outcome != "" {
		outcomeV = string(e.Outcome)
	}
	if e.ErrorCount != nil {
		errCount = *e.ErrorCount
	}
	var importHead any
	if e.ImportHead != nil {
		b, err := json.Marshal(e.ImportHead)
		if err != nil {
			return ledger.Event{}, err
		}
		importHead = string(b)
	}
	var withheld any
	if len(e.Withheld) > 0 {
		b, err := json.Marshal(e.Withheld)
		if err != nil {
			return ledger.Event{}, err
		}
		withheld = string(b)
	}
	verified := 0
	if e.IdentityVerified {
		verified = 1
	}
	if _, err := t.q.ExecContext(ctx,
		`INSERT INTO access_events (`+eventColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ID, e.OwnerID, e.Seq, formatTime(e.TS), e.AgentID, verified, e.Client, e.SessionID,
		e.WorkspaceID, e.Purpose, string(entries), grant, decision, keyID, kind, outcomeV, errCount, e.PrevHash, e.Hash, importHead, withheld); err != nil {
		return ledger.Event{}, fmt.Errorf("sqlite: append event: %w", err)
	}
	return e, nil
}

func scanEvent(r scanner) (ledger.Event, error) {
	var (
		e        ledger.Event
		ts       string
		verified int
		entries  string
		grant    sql.NullString
		decision sql.NullString
		keyID    sql.NullString
		kind     sql.NullString
		outcome  sql.NullString
		errCount sql.NullInt64
		ihead    sql.NullString
		withheld sql.NullString
	)
	if err := r.Scan(&e.ID, &e.OwnerID, &e.Seq, &ts, &e.AgentID, &verified, &e.Client, &e.SessionID,
		&e.WorkspaceID, &e.Purpose, &entries, &grant, &decision, &keyID, &kind, &outcome, &errCount, &e.PrevHash, &e.Hash, &ihead, &withheld); err != nil {
		return ledger.Event{}, err
	}
	var err error
	if e.TS, err = parseTime(ts); err != nil {
		return ledger.Event{}, fmt.Errorf("sqlite: event %s ts: %w", e.ID, err)
	}
	e.IdentityVerified = verified == 1
	if err := json.Unmarshal([]byte(entries), &e.Entries); err != nil {
		return ledger.Event{}, fmt.Errorf("sqlite: event %s entries: %w", e.ID, err)
	}
	e.Decision = ledger.Decision(decision.String)
	e.KeyID = keyID.String
	e.Kind, e.Outcome = ledger.Kind(kind.String), ledger.Outcome(outcome.String)
	if errCount.Valid {
		n := int(errCount.Int64)
		e.ErrorCount = &n
	}
	if ihead.Valid {
		e.ImportHead = new(ledger.ImportHead)
		if err := json.Unmarshal([]byte(ihead.String), e.ImportHead); err != nil {
			return ledger.Event{}, fmt.Errorf("sqlite: event %s import_head: %w", e.ID, err)
		}
	}
	if withheld.Valid {
		if err := json.Unmarshal([]byte(withheld.String), &e.Withheld); err != nil {
			return ledger.Event{}, fmt.Errorf("sqlite: event %s withheld: %w", e.ID, err)
		}
	}
	if grant.Valid {
		g := grant.String
		e.GrantID = &g
	}
	return e, nil
}
