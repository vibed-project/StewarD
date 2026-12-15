package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/oklog/ulid/v2"

	"github.com/vibed-project/StewarD/internal/store"
)

const proposalColumns = `id, owner_id, agent_id, key_id, kind, target_entry_id, target_version, draft, reason, status, created_at, decided_at, result_entry_id, result_version, decided_by, enc_key`

func (s *Store) GetProposal(ctx context.Context, ownerID, id string) (store.Proposal, error) {
	return s.reader().GetProposal(ctx, ownerID, id)
}

func (s *Store) ListProposals(ctx context.Context, ownerID string, f store.ProposalFilter) ([]store.Proposal, error) {
	return s.reader().ListProposals(ctx, ownerID, f)
}

func (s *Store) CountPending(ctx context.Context, ownerID, agentID string) (int, error) {
	return s.reader().CountPending(ctx, ownerID, agentID)
}

func (s *Store) CreateProposal(ctx context.Context, ownerID string, p store.Proposal) (out store.Proposal, err error) {
	err = s.inTx(ctx, func(t *tx) error { out, err = t.CreateProposal(ctx, ownerID, p); return err })
	return out, err
}

func (s *Store) SetProposalStatus(ctx context.Context, ownerID, id string, to store.ProposalStatus, decidedBy, resultID string, resultVersion int, from ...store.ProposalStatus) (out store.Proposal, err error) {
	err = s.inTx(ctx, func(t *tx) error {
		out, err = t.SetProposalStatus(ctx, ownerID, id, to, decidedBy, resultID, resultVersion, from...)
		return err
	})
	return out, err
}

func (t *tx) GetProposal(ctx context.Context, ownerID, id string) (store.Proposal, error) {
	if err := t.lock(ctx, ownerID, false); err != nil {
		return store.Proposal{}, err
	}
	p, err := t.scanProposal(ctx, t.q.QueryRowContext(ctx, `SELECT `+proposalColumns+` FROM proposals WHERE owner_id = ? AND id = ?`, ownerID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return store.Proposal{}, store.ErrNotFound
	}
	return p, err
}

func (t *tx) ListProposals(ctx context.Context, ownerID string, f store.ProposalFilter) ([]store.Proposal, error) {
	if err := t.lock(ctx, ownerID, false); err != nil {
		return nil, err
	}
	query, args := `SELECT `+proposalColumns+` FROM proposals WHERE owner_id = ?`, []any{ownerID}
	if f.Status != "" {
		query += ` AND status = ?`
		args = append(args, string(f.Status))
	}
	if f.AgentID != "" {
		query += ` AND agent_id = ?`
		args = append(args, f.AgentID)
	}
	rows, err := t.q.QueryContext(ctx, query+` ORDER BY created_at DESC, id DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("postgres: list proposals: %w", err)
	}
	stored, err := collect(rows, scanProposalRow)
	if err != nil {
		return nil, err
	}
	out := make([]store.Proposal, len(stored))
	for i, row := range stored {
		if out[i], err = t.openProposal(ctx, row); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (t *tx) CountPending(ctx context.Context, ownerID, agentID string) (int, error) {
	if err := t.lock(ctx, ownerID, false); err != nil {
		return 0, err
	}
	var n int
	err := t.q.QueryRowContext(ctx, `SELECT COUNT(*) FROM proposals WHERE owner_id = ? AND agent_id = ? AND status = 'pending'`,
		ownerID, agentID).Scan(&n)
	return n, err
}

func (t *tx) CreateProposal(ctx context.Context, ownerID string, p store.Proposal) (store.Proposal, error) {
	switch {
	case p.AgentID == "" || p.KeyID == "" || p.Reason == "":
		return store.Proposal{}, errors.New("postgres: create proposal: agent, key and reason are required")
	case p.Kind != store.ProposeCreate && p.Kind != store.ProposeUpdate && p.Kind != store.ProposeDelete:
		return store.Proposal{}, fmt.Errorf("postgres: create proposal: unknown kind %q", p.Kind)
	case (p.Kind == store.ProposeCreate) != (p.TargetEntryID == ""):
		return store.Proposal{}, errors.New("postgres: create proposal: only update and delete name a target")
	case p.Kind != store.ProposeCreate && p.TargetVersion < 1:
		return store.Proposal{}, errors.New("postgres: create proposal: update and delete need the target version")
	case (p.Kind == store.ProposeDelete) != (p.Draft == nil):
		return store.Proposal{}, errors.New("postgres: create proposal: create and update carry a draft, delete does not")
	}
	if err := t.lock(ctx, ownerID, true); err != nil {
		return store.Proposal{}, err
	}
	now := ts(t.now())
	if p.TargetEntryID != "" {
		if _, err := t.q.ExecContext(ctx, `UPDATE proposals SET status = 'superseded', decided_at = ?
			WHERE owner_id = ? AND agent_id = ? AND target_entry_id = ? AND status IN ('pending', 'stale')`,
			now, ownerID, p.AgentID, p.TargetEntryID); err != nil {
			return store.Proposal{}, fmt.Errorf("postgres: supersede proposal: %w", err)
		}
	}
	var draft any
	if p.Draft != nil {
		b, err := json.Marshal(p.Draft)
		if err != nil {
			return store.Proposal{}, err
		}
		draft = string(b)
	}
	var target, version any
	if p.TargetEntryID != "" {
		target, version = p.TargetEntryID, p.TargetVersion
	}
	p.ID, p.OwnerID, p.Status, p.CreatedAt = ulid.Make().String(), ownerID, store.ProposalPending, now
	p.DecidedAt, p.ResultEntryID, p.ResultVersion = nil, "", 0
	dk, err := t.writeKey(ctx, ownerID)
	if err != nil {
		return store.Proposal{}, err
	}
	if _, err := t.q.ExecContext(ctx, `INSERT INTO proposals (`+proposalColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?, NULL, NULL, NULL, NULL, ?)`,
		p.ID, ownerID, p.AgentID, p.KeyID, string(p.Kind), target, version,
		sealColumn(dk, kindProposal, p.ID, "draft", draft), sealColumn(dk, kindProposal, p.ID, "reason", p.Reason), now, encKey(dk)); err != nil {
		return store.Proposal{}, fmt.Errorf("postgres: create proposal: %w", err)
	}
	return p, nil
}

func (t *tx) SetProposalStatus(ctx context.Context, ownerID, id string, to store.ProposalStatus, decidedBy, resultID string, resultVersion int, from ...store.ProposalStatus) (store.Proposal, error) {
	if err := t.lock(ctx, ownerID, true); err != nil {
		return store.Proposal{}, err
	}
	p, err := t.GetProposal(ctx, ownerID, id)
	if err != nil {
		return store.Proposal{}, err
	}
	if !slices.Contains(from, p.Status) {
		return store.Proposal{}, fmt.Errorf("%w: proposal %s is %s", store.ErrInvalidState, id, p.Status)
	}
	if decidedBy != "" && decidedBy != store.DecidedByUser && !strings.HasPrefix(decidedBy, "rule:") {
		return store.Proposal{}, fmt.Errorf("postgres: decided_by %q: want user or rule:<id>", decidedBy)
	}
	if (to == store.ProposalApproved) != (resultID != "") {
		return store.Proposal{}, errors.New("postgres: an approved proposal needs the resulting entry, other states none")
	}
	var rid, rver any
	if resultID != "" {
		rid, rver = resultID, resultVersion
	}
	if to == store.ProposalUndone { // keeps the entry the rule wrote
		rid, rver = p.ResultEntryID, p.ResultVersion
	}
	var by any = p.DecidedBy
	if decidedBy != "" {
		by = decidedBy
	}
	if by == "" {
		by = nil
	}
	var decided any = ts(t.now())
	if to == store.ProposalStale {
		decided = nil // still open for a decision
	}
	if to == store.ProposalUndone {
		decided = optTime(p.DecidedAt) // when the rule decided; its daily cap counts that
	}
	if _, err := t.q.ExecContext(ctx, `UPDATE proposals SET status = ?, decided_at = ?, result_entry_id = ?, result_version = ?, decided_by = ?
		WHERE owner_id = ? AND id = ?`, string(to), decided, rid, rver, by, ownerID, id); err != nil {
		return store.Proposal{}, fmt.Errorf("postgres: update proposal: %w", err)
	}
	return t.GetProposal(ctx, ownerID, id)
}

// proposalRow is a proposal as stored: its content may be encrypted.
type proposalRow struct {
	p                  store.Proposal
	draft, reason, enc sql.NullString
}

func scanProposalRow(r scanner) (proposalRow, error) {
	var (
		row                proposalRow
		p                  = &row.p
		kind, status       string
		target             sql.NullString
		version, resultVer sql.NullInt64
		decidedBy          sql.NullString
		resultEntry        sql.NullString
		decided            sql.NullTime
	)
	if err := r.Scan(&p.ID, &p.OwnerID, &p.AgentID, &p.KeyID, &kind, &target, &version, &row.draft, &row.reason, &status,
		&p.CreatedAt, &decided, &resultEntry, &resultVer, &decidedBy, &row.enc); err != nil {
		return proposalRow{}, err
	}
	p.Kind, p.Status = store.ProposalKind(kind), store.ProposalStatus(status)
	p.TargetEntryID, p.TargetVersion = target.String, int(version.Int64)
	p.ResultEntryID, p.ResultVersion = resultEntry.String, int(resultVer.Int64)
	p.DecidedBy = decidedBy.String
	p.CreatedAt, p.DecidedAt = p.CreatedAt.UTC(), fromNull(decided)
	return row, nil
}

// openProposal decrypts and decodes a stored proposal.
func (t *tx) openProposal(ctx context.Context, row proposalRow) (store.Proposal, error) {
	p := row.p
	if err := t.open(ctx, p.OwnerID, kindProposal, p.ID, row.enc, sealed{"draft", &row.draft}, sealed{"reason", &row.reason}); err != nil {
		return store.Proposal{}, err
	}
	p.Reason = row.reason.String
	if row.draft.Valid {
		var d store.EntryDraft
		if err := json.Unmarshal([]byte(row.draft.String), &d); err != nil {
			return store.Proposal{}, fmt.Errorf("postgres: proposal %s draft: %w", p.ID, err)
		}
		p.Draft = &d
	}
	return p, nil
}

func (t *tx) scanProposal(ctx context.Context, r scanner) (store.Proposal, error) {
	row, err := scanProposalRow(r)
	if err != nil {
		return store.Proposal{}, err
	}
	return t.openProposal(ctx, row)
}
