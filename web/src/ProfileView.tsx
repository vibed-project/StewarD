import { useCallback, useEffect, useMemo, useState } from "react";
import { api, errorMessage } from "./api";
import { formatTime } from "./format";
import { draftFrom, emptyDraft, EntryForm, formLabel, toInput, TypedSummary } from "./EntryForm";
import type { Draft } from "./EntryForm";
import { CATEGORIES, CATEGORY_HINT, CATEGORY_LABEL, isEditableScope, SOURCE_PREFIX } from "./types";
import type { Entry } from "./types";

const SCOPE_RANK: Record<string, number> = { org: 1, team: 2, user: 3, workspace: 4, agent: 5 };
const scopeRank = (s: string) => SCOPE_RANK[s.split(":")[0] ?? ""] ?? 9;

export function ProfileView({ onShowReads }: { onShowReads: (entryId: string) => void }) {
  const [entries, setEntries] = useState<Entry[] | null>(null);
  const [error, setError] = useState("");
  const [scopeFilter, setScopeFilter] = useState("all");
  const [editing, setEditing] = useState<{ id: string | null; draft: Draft } | null>(null);

  const load = useCallback(async () => {
    try {
      setEntries(await api.listEntries());
      setError("");
    } catch (e) {
      setError(errorMessage(e));
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const scopes = useMemo(() => {
    const s = new Set((entries ?? []).map((e) => e.scope));
    return [...s].sort((a, b) => scopeRank(a) - scopeRank(b) || a.localeCompare(b));
  }, [entries]);

  const visible = (entries ?? []).filter((e) => scopeFilter === "all" || e.scope === scopeFilter);

  const save = async () => {
    if (!editing) return;
    try {
      const input = toInput(editing.draft);
      if (editing.id) {
        const cur = entries?.find((e) => e.id === editing.id);
        await api.updateEntry(editing.id, { ...input, version: cur?.version });
      } else {
        await api.createEntry(input);
      }
      setEditing(null);
      await load();
    } catch (e) {
      setError(errorMessage(e));
    }
  };

  const remove = async (e: Entry) => {
    try {
      await api.deleteEntry(e.id, e.version);
      await load();
    } catch (err) {
      setError(errorMessage(err));
    }
  };

  if (entries === null && !error) return <p className="muted">Loading…</p>;

  return (
    <div className="profile">
      <div className="toolbar">
        <label>
          Scope{" "}
          <select value={scopeFilter} onChange={(e) => setScopeFilter(e.target.value)}>
            <option value="all">All scopes</option>
            {scopes.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </select>
        </label>
        <span className="muted small">
          Order, weakest to strongest: org → team → user → workspace → agent. For the same key, the stronger scope wins,
          except boundaries, which always add up.
        </span>
      </div>

      {error && (
        <div className="banner error" role="alert">
          {error}
          <button className="link" onClick={() => setError("")}>
            dismiss
          </button>
        </div>
      )}

      {CATEGORIES.map((cat) => {
        const items = visible
          .filter((e) => e.category === cat)
          .sort((a, b) => scopeRank(a.scope) - scopeRank(b.scope) || (a.key ?? "").localeCompare(b.key ?? ""));
        const creatingHere = editing && editing.id === null && editing.draft.category === cat;
        return (
          <section key={cat} className={`category cat-${cat}`}>
            <div className="category-head">
              <h2>{CATEGORY_LABEL[cat]}</h2>
              <button className="secondary" onClick={() => setEditing({ id: null, draft: emptyDraft(cat) })}>
                Add
              </button>
            </div>
            <p className="muted small">{CATEGORY_HINT[cat]}</p>
            {creatingHere && editing && (
              <EntryForm draft={editing.draft} onChange={(d) => setEditing({ ...editing, draft: d })} onSave={save} onCancel={() => setEditing(null)} />
            )}
            {items.length === 0 && !creatingHere && <p className="muted empty">Nothing here yet.</p>}
            <ul className="entries">
              {items.map((e) =>
                editing?.id === e.id ? (
                  <li key={e.id}>
                    <EntryForm draft={editing.draft} onChange={(d) => setEditing({ ...editing, draft: d })} onSave={save} onCancel={() => setEditing(null)} />
                  </li>
                ) : (
                  <EntryRow key={e.id} entry={e} onEdit={() => setEditing({ id: e.id, draft: draftFrom(e) })} onDelete={() => remove(e)} onShowReads={() => onShowReads(e.id)} />
                ),
              )}
            </ul>
          </section>
        );
      })}
    </div>
  );
}

function EntryRow(props: { entry: Entry; onEdit: () => void; onDelete: () => void; onShowReads: () => void }) {
  const { entry: e } = props;
  const [confirming, setConfirming] = useState(false);
  const editable = isEditableScope(e.scope);
  return (
    <li className="entry">
      <div className="entry-text">{e.value.text}</div>
      <TypedSummary entry={e} />
      <div className="entry-meta">
        <span className="chip scope">{e.scope}</span>
        {e.key && <span className="chip">key {e.key}</span>}
        {formLabel(e) && <span className="chip form">{formLabel(e)}</span>}
        {e.source.startsWith(SOURCE_PREFIX) && (
          <span className="chip" title="You approved this from an agent's proposal">
            proposed by {e.source.slice(SOURCE_PREFIX.length)}
          </span>
        )}
        {e.sensitivity !== "normal" && <span className={`chip sens-${e.sensitivity}`}>{e.sensitivity}</span>}
        <span className="muted small" title={`created ${formatTime(e.created_at)}`}>
          v{e.version} · {formatTime(e.updated_at)}
        </span>
        {e.sensitivity === "restricted" && <span className="muted small">never delivered in local mode</span>}
      </div>
      <div className="entry-actions">
        <button className="link" onClick={props.onShowReads}>
          Who read this
        </button>
        {editable ? (
          confirming ? (
            <>
              <span className="small">Delete this entry?</span>
              <button className="link danger" onClick={props.onDelete}>
                Delete
              </button>
              <button className="link" onClick={() => setConfirming(false)}>
                Keep
              </button>
            </>
          ) : (
            <>
              <button className="link" onClick={props.onEdit}>
                Edit
              </button>
              <button className="link danger" onClick={() => setConfirming(true)}>
                Delete
              </button>
            </>
          )
        ) : (
          <span className="muted small">Set by your {e.scope}; read-only here</span>
        )}
      </div>
    </li>
  );
}
