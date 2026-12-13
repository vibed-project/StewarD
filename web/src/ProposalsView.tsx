import { useCallback, useEffect, useState } from "react";
import { api, ApiError, errorMessage } from "./api";
import { draftFrom, EntryForm, formLabel, toInput, TypedSummary } from "./EntryForm";
import type { Draft } from "./EntryForm";
import { formatTime } from "./format";
import { byRule, CATEGORY_LABEL, undoable } from "./types";
import type { Entry, EntryDraft, Proposal, ProposalDetail } from "./types";

// The proposals inbox (spec/proposals.md): agents suggest, the user decides.

const isOpen = (p: Proposal) => p.status === "pending" || p.status === "stale";

export function ProposalsView({ onChanged }: { onChanged: () => void }) {
  const [all, setAll] = useState<Proposal[] | null>(null);
  const [error, setError] = useState("");
  const [showDecided, setShowDecided] = useState(false);

  const load = useCallback(async () => {
    try {
      setAll(await api.proposals());
      setError("");
    } catch (e) {
      setError(errorMessage(e));
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const decided = () => {
    void load();
    onChanged();
  };

  if (all === null && !error) return <p className="muted">Loading…</p>;
  const open = (all ?? []).filter(isOpen);
  const done = (all ?? []).filter((p) => !isOpen(p));
  // Rule approvals of the last 7 days that can still be undone.
  const weekAgo = Date.now() - 7 * 24 * 3600 * 1000;
  const recentByRule = done.filter((p) => undoable(p) && new Date(p.decided_at ?? p.created_at).getTime() > weekAgo);

  return (
    <div className="proposals">
      <p className="muted small">
        Agents can suggest changes to your profile. Nothing changes until you approve, unless you gave the agent an
        approval rule (Agents tab); you can edit a suggestion first. Approved entries are marked with the agent that
        proposed them.
      </p>
      {error && (
        <div className="banner error" role="alert">
          {error}
        </div>
      )}
      {open.length === 0 ? (
        <section>
          <p className="muted empty">No suggestions are waiting for you.</p>
        </section>
      ) : (
        open.map((p) => <ProposalCard key={p.id} proposal={p} onDecided={decided} />)
      )}
      {recentByRule.length > 0 && (
        <section>
          <h2>Approved by your rules</h2>
          <p className="muted small">Saved without asking you in the last 7 days. Undo puts the entry back as it was.</p>
          <ul className="entries">
            {recentByRule.map((p) => (
              <DecidedRow key={p.id} p={p} onUndone={decided} />
            ))}
          </ul>
        </section>
      )}
      {done.length > 0 && (
        <section>
          <div className="category-head">
            <h2>Decided</h2>
            <button className="link" onClick={() => setShowDecided(!showDecided)}>
              {showDecided ? "Hide" : `Show ${done.length}`}
            </button>
          </div>
          {showDecided && (
            <ul className="entries">
              {done.map((p) => (
                <DecidedRow key={p.id} p={p} onUndone={decided} />
              ))}
            </ul>
          )}
        </section>
      )}
    </div>
  );
}

/** A decided suggestion; one an approval rule approved can be undone here. */
function DecidedRow({ p, onUndone }: { p: Proposal; onUndone: () => void }) {
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const undo = async () => {
    setBusy(true);
    setError("");
    try {
      await api.undoProposal(p.id);
      onUndone();
    } catch (e) {
      setError(errorMessage(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <li className="entry">
      <div className="entry-meta">
        <strong>{p.agent_id}</strong> <span className="muted small">{kindVerb(p)}</span>
        <span className={"chip proposal-" + p.status}>{p.status}</span>
        {byRule(p) && (
          <span className="chip by-rule" title="Approved without asking you by the agent's approval rule (Agents tab)">
            by rule
          </span>
        )}
        <span className="muted small">{formatTime(p.decided_at ?? p.created_at)}</span>
      </div>
      <div className="small">
        <span className="muted">Suggested:</span> {p.draft?.value.text ?? <em className="muted">delete the entry</em>}{" "}
        <span className="muted">— “{p.reason}”</span>
        {p.status === "approved" && p.result_version !== undefined && p.kind !== "delete" && (
          <span className="muted">
            {" "}
            · saved as v{p.result_version}
            {byRule(p) ? "" : " (with any edit you made)"}
          </span>
        )}
        {p.status === "undone" && <span className="muted"> · you undid it</span>}
      </div>
      {undoable(p) && (
        <div className="entry-actions">
          <button className="link" disabled={busy} onClick={() => void undo()}>
            {p.kind === "create" ? "Undo (delete the entry)" : "Undo (restore the previous version)"}
          </button>
          {error && <span className="small error-text">{error}</span>}
        </div>
      )}
    </li>
  );
}

function kindVerb(p: Proposal): string {
  return p.kind === "create" ? "suggests a new entry" : p.kind === "update" ? "suggests a change" : "suggests deleting an entry";
}

function ProposalCard({ proposal, onDecided }: { proposal: Proposal; onDecided: () => void }) {
  const [detail, setDetail] = useState<ProposalDetail | null>(null);
  const [error, setError] = useState("");
  const [editing, setEditing] = useState<Draft | null>(null);
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    try {
      setDetail(await api.proposal(proposal.id));
    } catch (e) {
      setError(errorMessage(e));
    }
  }, [proposal.id]);

  useEffect(() => {
    void load();
  }, [load]);

  const p = detail?.proposal ?? proposal;
  const changed = !!detail?.current && !!detail.base && detail.current.version !== detail.base.version;
  const gone = p.kind !== "create" && !!detail && (!detail.current || !!detail.current.deleted_at);
  const stale = p.status === "stale" || changed;
  const category = p.draft?.category ?? detail?.current?.category ?? detail?.base?.category;

  const act = async (fn: () => Promise<unknown>) => {
    setBusy(true);
    setError("");
    try {
      await fn();
      onDecided();
    } catch (e) {
      // A stale approve marks the proposal stale; show the new state.
      if (e instanceof ApiError && e.code === "stale") await load();
      setError(errorMessage(e));
    } finally {
      setBusy(false);
    }
  };

  const approve = (draft?: Draft) =>
    act(() => api.approveProposal(p.id, { draft: draft ? toInput(draft) : undefined, rebase: stale }));

  return (
    <section className={"proposal attention" + (category === "boundary" ? " cat-boundary" : "")}>
      <div className="agent-head">
        <strong>{p.agent_id}</strong>
        <span>{kindVerb(p)}</span>
        {category && <span className="chip">{CATEGORY_LABEL[category]}</span>}
        {stale && <span className="chip proposal-stale">changed since</span>}
        <span className="muted small">{formatTime(p.created_at)}</span>
      </div>
      <blockquote className="reason">“{p.reason}”</blockquote>

      {error && (
        <div className="banner error" role="alert">
          {error}
        </div>
      )}
      {detail === null ? (
        <p className="muted small">Loading…</p>
      ) : (
        <Diff detail={detail} />
      )}
      {stale && !gone && (
        <p className="banner warn small" role="status">
          You changed this entry after the agent saw it (version {p.target_version}, now {detail?.current?.version}). Approving
          applies the suggestion on top of the current version. Check the “Now” column first.
        </p>
      )}
      {gone && <p className="banner warn small">This entry has been deleted since; the suggestion can only be rejected.</p>}

      {editing ? (
        <EntryForm
          draft={editing}
          onChange={setEditing}
          onSave={() => void approve(editing)}
          onCancel={() => setEditing(null)}
          saveLabel={stale ? "Apply my version" : "Approve my version"}
          note="Your edit is saved instead of the agent's draft, still marked as proposed by the agent."
        />
      ) : (
        <div className="form-actions">
          <button disabled={busy || gone || detail === null} onClick={() => void approve()}>
            {p.kind === "delete" ? "Delete entry" : stale ? "Apply to current version" : "Approve"}
          </button>
          {p.draft && (
            <button className="secondary" disabled={busy || gone} onClick={() => setEditing(draftFrom(p.draft as EntryDraft))}>
              Edit, then approve
            </button>
          )}
          <button className="secondary" disabled={busy} onClick={() => void act(() => api.rejectProposal(p.id))}>
            Reject
          </button>
        </div>
      )}
    </section>
  );
}

type Side = Pick<Entry, "scope" | "category" | "key" | "value" | "sensitivity"> & { schema?: Entry["schema"] };

const FIELDS: { label: string; get: (e: Side) => string }[] = [
  { label: "Text", get: (e) => e.value.text },
  { label: "Applies to", get: (e) => e.scope },
  { label: "Key", get: (e) => e.key ?? "" },
  { label: "Sensitivity", get: (e) => e.sensitivity },
  { label: "Form", get: (e) => formLabel(e) || "Free text" },
  { label: "Content", get: (e) => JSON.stringify([e.schema ?? null, e.value.data ?? null]) },
];

/** Field-by-field comparison: what the agent saw, what is there now, and the suggestion. */
function Diff({ detail }: { detail: ProposalDetail }) {
  const { proposal: p, base, current } = detail;
  const cols: { title: string; e: Side | null; strike?: boolean }[] = [];
  if (p.kind === "create") {
    cols.push({ title: "New entry", e: p.draft ?? null });
  } else {
    const changed = !!base && !!current && base.version !== current.version;
    if (changed) cols.push({ title: `Agent saw (v${base?.version})`, e: base });
    cols.push({ title: current ? `Now (v${current.version})` : "Now", e: current && !current.deleted_at ? current : null });
    cols.push(p.kind === "delete" ? { title: "Suggested", e: current, strike: true } : { title: "Suggested", e: p.draft ?? null });
  }
  const ref = cols.length > 1 ? (cols[cols.length - 2]?.e ?? null) : null;
  const last = cols[cols.length - 1]?.e ?? null;
  return (
    <table className="diff">
      <thead>
        <tr>
          <th></th>
          {cols.map((c) => (
            <th key={c.title}>{c.title}</th>
          ))}
        </tr>
      </thead>
      <tbody>
        {FIELDS.map((f) => {

          const differs = !!ref && !!last && f.get(ref) !== f.get(last);
          return (
            <tr key={f.label} className={differs ? "changed" : ""}>
              <th scope="row">{f.label}</th>
              {cols.map((c, i) => (
                <td key={c.title} className={c.strike ? "strike" : i === cols.length - 1 && differs ? "new" : ""}>
                  {c.e === null ? (
                    <span className="muted">—</span>
                  ) : f.label === "Content" ? (
                    formLabel(c.e) ? <TypedSummary entry={c.e} /> : <span className="muted">—</span>
                  ) : (
                    <span className="pre">{f.get(c.e) || <span className="muted">—</span>}</span>
                  )}
                </td>
              ))}
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}
