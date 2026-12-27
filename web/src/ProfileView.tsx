import { useCallback, useEffect, useMemo, useState } from "react";
import { api, errorMessage } from "./api";
import { ExportButton } from "./ExportButton";
import { ImportButton } from "./ImportButton";
import { formatTime } from "./format";
import { draftFrom, emptyDraft, EntryForm, formLabel, toInput, TypedSummary } from "./EntryForm";
import type { Draft } from "./EntryForm";
import { readableSpaces, useSession } from "./session";
import { CATEGORIES, CATEGORY_HINT, CATEGORY_LABEL, isEditableScope, OWN, scopeLabel, SOURCE_PREFIX, teamOf, undoable } from "./types";
import type { Entry, Proposal, Space } from "./types";

const SCOPE_RANK: Record<string, number> = { org: 1, team: 2, user: 3, workspace: 4, agent: 5 };
const scopeRank = (s: string) => SCOPE_RANK[s.split(/[: ]/)[0] ?? ""] ?? 9;

/**
 * Same-key entries of two or more of the user's teams with no user entry
 * for the key: the user's agents get all of them (merge-rules.md#several-teams).
 * Returns, per entry id, the other teams in the conflict.
 */
export function teamConflicts(entries: Entry[]): Map<string, string[]> {
  const out = new Map<string, string[]>();
  const groups = new Map<string, Entry[]>();
  for (const e of entries) {
    if (!e.key || e.category === "boundary") continue;
    const k = `${e.category}\u0000${e.key}`;
    groups.set(k, [...(groups.get(k) ?? []), e]);
  }
  for (const g of groups.values()) {
    if (g.some((e) => e.scope === "user")) continue;
    const teams = g.filter((e) => teamOf(e));
    if (new Set(teams.map(teamOf)).size < 2) continue;
    for (const e of teams) out.set(e.id, [...new Set(teams.map(teamOf).filter((t) => t !== teamOf(e)))].sort());
  }
  return out;
}

/**
 * The entries of one space. The own profile (space OWN) also shows, read-only,
 * the org and team entries the user's agents receive in shared mode.
 */
export function ProfileView({
  space = OWN,
  canWrite = true,
  intro,
  onShowReads,
}: {
  space?: Space;
  canWrite?: boolean;
  intro?: string;
  onShowReads?: (entryId: string) => void;
}) {
  const me = useSession();
  const own = space.kind === "own";
  const spaceKey = JSON.stringify(space);
  const inherited = useMemo(() => (own ? readableSpaces(me).filter((s) => s.kind !== "own") : []), [own, me]);
  // What this view writes: the user's scopes in their profile, else the space's one scope.
  const writable = (scope: string) => canWrite && (own ? isEditableScope(scope) : scope === space.kind);
  const [entries, setEntries] = useState<Entry[] | null>(null);
  // Rule approvals that wrote an entry's current version, by "id@version": they can be undone.
  const [byRule, setByRule] = useState<Map<string, Proposal>>(new Map());
  const [error, setError] = useState("");
  const [scopeFilter, setScopeFilter] = useState("all");
  const [editing, setEditing] = useState<{ id: string | null; draft: Draft } | null>(null);

  const load = useCallback(async () => {
    try {
      const lists = await Promise.all([api.listEntries(space), ...inherited.map((s) => api.listEntries(s))]);
      setEntries(lists.flat());
      if (own && canWrite) {
        const approved = await api.proposals("approved");
        setByRule(new Map(approved.filter(undoable).map((p) => [`${p.result_entry_id}@${p.result_version}`, p])));
      }
      setError("");
    } catch (e) {
      setError(errorMessage(e));
    }
    // spaceKey stands for space, which callers build anew on each render.
  }, [spaceKey, inherited, own, canWrite]);

  useEffect(() => {
    void load();
  }, [load]);

  const scopes = useMemo(() => {
    const s = new Set((entries ?? []).map(scopeLabel));
    return [...s].sort((a, b) => scopeRank(a) - scopeRank(b) || a.localeCompare(b));
  }, [entries]);
  const conflicts = useMemo(() => (own ? teamConflicts(entries ?? []) : new Map<string, string[]>()), [own, entries]);

  const visible = (entries ?? []).filter((e) => scopeFilter === "all" || scopeLabel(e) === scopeFilter);

  const save = async () => {
    if (!editing) return;
    try {
      const input = toInput(editing.draft);
      if (editing.id) {
        const cur = entries?.find((e) => e.id === editing.id);
        await api.updateEntry(editing.id, { ...input, version: cur?.version }, space);
      } else {
        await api.createEntry(input, space);
      }
      setEditing(null);
      await load();
    } catch (e) {
      setError(errorMessage(e));
    }
  };

  const remove = async (e: Entry, forget: boolean) => {
    try {
      if (forget) await api.forgetEntry(e.id, e.version, space);
      else await api.deleteEntry(e.id, e.version, space);
      await load();
    } catch (err) {
      setError(errorMessage(err));
    }
  };

  const undo = async (p: Proposal) => {
    try {
      await api.undoProposal(p.id);
      await load();
    } catch (err) {
      setError(errorMessage(err));
    }
  };

  if (entries === null && !error) return <p className="muted">Loading…</p>;

  return (
    <div className="profile">
      {intro && <p className="muted">{intro}</p>}
      {!own && canWrite && (
        <div className="toolbar">
          <ExportButton
            space={space}
            label={space.kind === "org" ? "Export the org entries" : "Export the team entries"}
          />
          <span className="muted small">Every version of every entry here, as JSON. Space exports have no ledger.</span>
        </div>
      )}
      {!own && canWrite && entries !== null && entries.length === 0 && (
        <div className="space-import">
          <p className="muted small">
            This space is empty. Import its entries from an export, for example of your local StewarD: only{" "}
            {space.kind === "org" ? "org" : "team"} entries are taken, and restricted ones are refused.
          </p>
          <ImportButton space={space} onDone={() => void load()} />
        </div>
      )}
      {own && (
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
      )}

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
          .sort(
            (a, b) =>
              scopeRank(a.scope) - scopeRank(b.scope) ||
              scopeLabel(a).localeCompare(scopeLabel(b)) ||
              (a.key ?? "").localeCompare(b.key ?? ""),
          );
        const creatingHere = editing && editing.id === null && editing.draft.category === cat;
        return (
          <section key={cat} className={`category cat-${cat}`}>
            <div className="category-head">
              <h2>{CATEGORY_LABEL[cat]}</h2>
              {canWrite && (
                <button
                  className="secondary"
                  onClick={() => setEditing({ id: null, draft: emptyDraft(cat, space.kind === "own" ? "user" : space.kind) })}
                >
                  Add
                </button>
              )}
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
                  <EntryRow
                    key={e.id}
                    entry={e}
                    editable={writable(e.scope)}
                    shared={me.mode === "shared"}
                    onEdit={() => setEditing({ id: e.id, draft: draftFrom(e) })}
                    onDelete={(forget) => remove(e, forget)}
                    onShowReads={onShowReads && (() => onShowReads(e.id))}
                    rule={byRule.get(`${e.id}@${e.version}`)}
                    onUndo={undo}
                    conflict={conflicts.get(e.id)}
                    onSettle={
                      canWrite
                        ? () => setEditing({ id: null, draft: { ...emptyDraft(e.category, "user"), key: e.key ?? "" } })
                        : undefined
                    }
                  />
                ),
              )}
            </ul>
          </section>
        );
      })}
    </div>
  );
}

function EntryRow(props: {
  entry: Entry;
  editable: boolean;
  shared: boolean;
  onEdit: () => void;
  onDelete: (forget: boolean) => void;
  onShowReads?: () => void;
  /** The rule approval that wrote this version, if any. */
  rule?: Proposal;
  onUndo: (p: Proposal) => void;
  /** Other teams setting the same key, when the user has no entry for it. */
  conflict?: string[];
  onSettle?: () => void;
}) {
  const { entry: e, editable, rule, conflict } = props;
  const [confirming, setConfirming] = useState<"" | "delete" | "forget">("");
  const setBy =
    e.scope === "org"
      ? "your org's admins"
      : e.scope === "team"
        ? teamOf(e)
          ? `the admins of team ${teamOf(e)}`
          : "your team's admins"
        : "you";
  return (
    <li className="entry">
      <div className="entry-text">{e.value.text}</div>
      <TypedSummary entry={e} />
      <div className="entry-meta">
        <span className="chip scope">{scopeLabel(e)}</span>
        {conflict && (
          <span
            className="chip warn"
            title="Your teams disagree and neither outranks the other, so your agents get both. Your own entry for this key settles it."
          >
            conflicts with team {conflict.join(", team ")}
          </span>
        )}
        {e.key && <span className="chip">key {e.key}</span>}
        {formLabel(e) && <span className="chip form">{formLabel(e)}</span>}
        {e.source.startsWith(SOURCE_PREFIX) && (
          <span className="chip" title={rule ? "An agent proposed this" : "You approved this from an agent's proposal"}>
            proposed by {e.source.slice(SOURCE_PREFIX.length)}
          </span>
        )}
        {rule && (
          <span className="chip by-rule" title="Saved without asking you by the agent's approval rule (Agents tab)">
            approved by {rule.agent_id}'s rule
          </span>
        )}
        {e.sensitivity !== "normal" && <span className={`chip sens-${e.sensitivity}`}>{e.sensitivity}</span>}
        <span className="muted small" title={`created ${formatTime(e.created_at)}`}>
          v{e.version} · {formatTime(e.updated_at)}
        </span>
        {e.sensitivity === "restricted" && <span className="muted small">delivered only where a grant allows restricted entries</span>}
      </div>
      <div className="entry-actions">
        {props.onShowReads && (
          <button className="link" onClick={props.onShowReads}>
            Who read this
          </button>
        )}
        {conflict && props.onSettle && (
          <button className="link" title="Add your own entry with this key; it wins over both teams" onClick={props.onSettle}>
            Settle with my own entry
          </button>
        )}
        {editable ? (
          confirming === "delete" ? (
            <>
              <span className="small">Delete this entry? Its history stays.</span>
              <button className="link danger" onClick={() => props.onDelete(false)}>
                Delete
              </button>
              <button className="link" onClick={() => setConfirming("")}>
                Keep
              </button>
            </>
          ) : confirming === "forget" ? (
            <>
              <span className="small">
                Forget this entry{e.version > 1 ? ` and all ${e.version} versions` : ""} for good? Records of who read it stay,
                without its text. This cannot be undone.
              </span>
              <button className="link danger" onClick={() => props.onDelete(true)}>
                Forget for good
              </button>
              <button className="link" onClick={() => setConfirming("")}>
                Keep
              </button>
            </>
          ) : (
            <>
              {rule && (
                <button className="link" title="Put the entry back as it was before the rule's change" onClick={() => props.onUndo(rule)}>
                  Undo
                </button>
              )}
              <button className="link" onClick={props.onEdit}>
                Edit
              </button>
              <button className="link danger" onClick={() => setConfirming("delete")}>
                Delete
              </button>
              <button
                className="link danger"
                title="Remove this entry and every earlier version for good"
                onClick={() => setConfirming("forget")}
              >
                Forget
              </button>
            </>
          )
        ) : (
          <span className="muted small">{props.shared ? `Set by ${setBy}; read-only here` : `Set by your ${e.scope}; read-only here`}</span>
        )}
      </div>
    </li>
  );
}
