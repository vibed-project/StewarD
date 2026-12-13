import { useState } from "react";
import { CATEGORIES, CATEGORY_LABEL, DEFAULT_SCOPES } from "./types";
import type { Category, Grant, GrantInput } from "./types";

const SCOPE_CHOICES: { pattern: string; label: string; note?: string }[] = [
  { pattern: "user", label: "Entries for all my agents" },
  { pattern: "workspace:*", label: "Workspace entries (any workspace)" },
  { pattern: "agent", label: "Entries written for this agent" },
  { pattern: "org", label: "Organization defaults", note: "set by your org in shared mode" },
  { pattern: "team", label: "Team defaults", note: "set by your team in shared mode" },
];

/** Converts a stored RFC 3339 time to a datetime-local value and back. */
function toLocalInput(iso: string | null | undefined): string {
  if (!iso) return "";
  const d = new Date(iso);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function GrantEditor(props: {
  agentId: string;
  initial?: Grant;
  saveLabel: string;
  onSave: (g: GrantInput) => Promise<void>;
  onCancel: () => void;
}) {
  const init = props.initial;
  const [cats, setCats] = useState<Set<Category>>(new Set(init?.categories ?? CATEGORIES));
  const initScopes = init?.scopes ?? DEFAULT_SCOPES;
  const [scopes, setScopes] = useState<Set<string>>(new Set(initScopes.filter((s) => SCOPE_CHOICES.some((c) => c.pattern === s))));
  const [workspaces, setWorkspaces] = useState(
    initScopes
      .filter((s) => s.startsWith("workspace:") && s !== "workspace:*")
      .map((s) => s.slice("workspace:".length))
      .join(", "),
  );
  const [restricted, setRestricted] = useState(init?.include_restricted ?? false);
  const [expires, setExpires] = useState(toLocalInput(init?.expires_at));
  const [busy, setBusy] = useState(false);

  const toggle = <T,>(set: Set<T>, v: T, on: boolean) => {
    const n = new Set(set);
    if (on) n.add(v);
    else n.delete(v);
    return n;
  };

  const wsList = workspaces
    .split(",")
    .map((w) => w.trim())
    .filter(Boolean);
  const wsValid = wsList.every((w) => /^[A-Za-z0-9_.:-]{1,128}$/.test(w));
  const allScopes = [...SCOPE_CHOICES.map((c) => c.pattern).filter((p) => scopes.has(p)), ...wsList.map((w) => "workspace:" + w)];
  const expiryDate = expires ? new Date(expires) : null;
  const expiryValid = !expiryDate || expiryDate.getTime() > Date.now();
  const valid = allScopes.length > 0 && wsValid && expiryValid;

  const save = async () => {
    setBusy(true);
    try {
      await props.onSave({
        categories: CATEGORIES.filter((c) => c === "boundary" || cats.has(c)),
        scopes: allScopes,
        include_restricted: restricted,
        expires_at: expiryDate ? expiryDate.toISOString() : null,
      });
    } finally {
      setBusy(false);
    }
  };

  return (
    <form
      className="grant-editor"
      onSubmit={(e) => {
        e.preventDefault();
        if (valid && !busy) void save();
      }}
    >
      <fieldset>
        <legend>What {props.agentId} may read</legend>
        {CATEGORIES.map((c) => (
          <label key={c} className="check">
            <input
              type="checkbox"
              checked={c === "boundary" || cats.has(c)}
              disabled={c === "boundary"}
              onChange={(e) => setCats(toggle(cats, c, e.target.checked))}
            />
            {CATEGORY_LABEL[c]}
            {c === "boundary" && <span className="muted small"> always: agents must know your hard constraints</span>}
          </label>
        ))}
        <p className="muted small">Entries you marked public are shared with every approved agent, whatever is ticked here.</p>
      </fieldset>
      <fieldset>
        <legend>From which scopes</legend>
        {SCOPE_CHOICES.map((c) => (
          <label key={c.pattern} className="check">
            <input type="checkbox" checked={scopes.has(c.pattern)} onChange={(e) => setScopes(toggle(scopes, c.pattern, e.target.checked))} />
            {c.label} {c.note && <span className="muted small">({c.note})</span>}
          </label>
        ))}
        {!scopes.has("workspace:*") && (
          <label>
            Only these workspaces{" "}
            <input value={workspaces} placeholder="e.g. kontor, steward" onChange={(e) => setWorkspaces(e.target.value)} aria-invalid={!wsValid} />
          </label>
        )}
        {allScopes.length === 0 && <p className="small error-text">Choose at least one scope.</p>}
      </fieldset>
      <fieldset>
        <legend>Limits</legend>
        <label className="check">
          <input type="checkbox" checked={restricted} onChange={(e) => setRestricted(e.target.checked)} />
          Also share entries marked <span className="chip sens-restricted">restricted</span>
        </label>
        <label>
          Expires{" "}
          <input type="datetime-local" value={expires} onChange={(e) => setExpires(e.target.value)} aria-invalid={!expiryValid} />
          {expires && (
            <button type="button" className="link" onClick={() => setExpires("")}>
              never
            </button>
          )}
        </label>
        {!expiryValid && <p className="small error-text">The expiry must be in the future.</p>}
      </fieldset>
      <div className="form-actions">
        <button type="submit" disabled={!valid || busy}>
          {props.saveLabel}
        </button>
        <button type="button" className="secondary" onClick={props.onCancel}>
          Cancel
        </button>
      </div>
    </form>
  );
}

export function GrantSummary({ g }: { g: Grant }) {
  return (
    <span className="small">
      {g.categories.map((c) => CATEGORY_LABEL[c]).join(", ")} · from {g.scopes.join(", ")}
      {g.include_restricted && <> · <span className="chip sens-restricted">incl. restricted</span></>}
      {g.expires_at && <> · until {new Date(g.expires_at).toLocaleString()}</>}
    </span>
  );
}
