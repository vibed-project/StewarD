import { useState } from "react";
import { formatTime } from "./format";
import { CATEGORY_LABEL, RULE_CATEGORIES, RULE_DEFAULT_CAP, RULE_MAX_CAP } from "./types";
import type { Category, Rule, RuleInput } from "./types";

// Approval rules (spec/proposals.md, ADR-0019): which of an agent's
// suggestions are approved without asking. A rule cannot be edited; saving
// makes a new one that replaces the agent's current rule.

const KIND_LABEL: Record<string, string> = { create: "new entries", update: "changes to entries" };
const KIND_CHOICE: Record<string, string> = { create: "Add new entries", update: "Change existing entries" };

function scopeLabel(pattern: string, agentId: string): string {
  switch (pattern) {
    case "agent":
      return `its own scope (agent:${agentId})`;
    case "workspace:*":
      return "any workspace";
    case "user":
      return "entries for all your agents (user)";
  }
  return pattern;
}

/** Converts a stored RFC 3339 time to a datetime-local value. */
function toLocalInput(iso: string | null | undefined): string {
  if (!iso) return "";
  const d = new Date(iso);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function RuleEditor(props: {
  agentId: string;
  initial?: Rule;
  onSave: (r: RuleInput) => Promise<void>;
  onCancel: () => void;
}) {
  const init = props.initial;
  const [kinds, setKinds] = useState<Set<string>>(new Set(init?.kinds ?? ["create", "update"]));
  const [cats, setCats] = useState<Set<Category>>(new Set(init?.categories ?? ["style", "preference"]));
  const [scopes, setScopes] = useState<Set<string>>(new Set(init?.scopes ?? ["agent"]));
  const [cap, setCap] = useState(String(init?.daily_cap ?? RULE_DEFAULT_CAP));
  const [expires, setExpires] = useState(toLocalInput(init?.expires_at));
  const [userOK, setUserOK] = useState(false);
  const [busy, setBusy] = useState(false);

  const toggle = <T,>(set: Set<T>, v: T, on: boolean) => {
    const n = new Set(set);
    if (on) n.add(v);
    else n.delete(v);
    return n;
  };

  const capNum = Number(cap);
  const capValid = Number.isInteger(capNum) && capNum >= 1 && capNum <= RULE_MAX_CAP;
  const expiryDate = expires ? new Date(expires) : null;
  const expiryValid = !expiryDate || expiryDate.getTime() > Date.now();
  const userScope = scopes.has("user");
  const valid = kinds.size > 0 && cats.size > 0 && scopes.size > 0 && capValid && expiryValid && (!userScope || userOK);

  const save = async () => {
    setBusy(true);
    try {
      await props.onSave({
        agent_id: props.agentId,
        kinds: ["create", "update"].filter((k) => kinds.has(k)),
        categories: RULE_CATEGORIES.filter((c) => cats.has(c)),
        scopes: ["agent", "workspace:*", "user"].filter((s) => scopes.has(s)),
        daily_cap: capNum,
        expires_at: expiryDate ? expiryDate.toISOString() : null,
      });
    } finally {
      setBusy(false);
    }
  };

  return (
    <form
      className="grant-editor rule-editor"
      onSubmit={(e) => {
        e.preventDefault();
        if (valid && !busy) void save();
      }}
    >
      <p className="muted small">
        Suggestions from {props.agentId} that fit everything below are saved at once, without asking you. You can undo each
        one. Boundaries, deletes and restricted entries always wait for you.
      </p>
      <fieldset>
        <legend>What it may do</legend>
        {(["create", "update"] as const).map((k) => (
          <label key={k} className="check">
            <input type="checkbox" checked={kinds.has(k)} onChange={(e) => setKinds(toggle(kinds, k, e.target.checked))} />
            {KIND_CHOICE[k]}
          </label>
        ))}
        {kinds.size === 0 && <p className="small error-text">Choose at least one.</p>}
      </fieldset>
      <fieldset>
        <legend>Which kinds of entries</legend>
        {RULE_CATEGORIES.map((c) => (
          <label key={c} className="check">
            <input type="checkbox" checked={cats.has(c)} onChange={(e) => setCats(toggle(cats, c, e.target.checked))} />
            {CATEGORY_LABEL[c]}
          </label>
        ))}
        <label className="check">
          <input type="checkbox" checked={false} disabled />
          {CATEGORY_LABEL.boundary} <span className="muted small">never: you decide every boundary</span>
        </label>
        {cats.size === 0 && <p className="small error-text">Choose at least one.</p>}
      </fieldset>
      <fieldset>
        <legend>In which scopes</legend>
        {(["agent", "workspace:*", "user"] as const).map((s) => (
          <label key={s} className="check">
            <input
              type="checkbox"
              checked={scopes.has(s)}
              onChange={(e) => {
                setScopes(toggle(scopes, s, e.target.checked));
                if (s === "user") setUserOK(false);
              }}
            />
            {scopeLabel(s, props.agentId)}
          </label>
        ))}
        {scopes.size === 0 && <p className="small error-text">Choose at least one scope.</p>}
        {userScope && (
          <div className="banner warn small stack" role="alert">
            <span>
              A <code>user</code> entry reaches every agent you use. Whatever {props.agentId} reads, a web page or a file,
              could make it suggest something that then changes what your other agents see.
            </span>
            <label className="check">
              <input type="checkbox" checked={userOK} onChange={(e) => setUserOK(e.target.checked)} />
              I understand; let {props.agentId} change entries for all my agents
            </label>
          </div>
        )}
      </fieldset>
      <fieldset>
        <legend>Limits</legend>
        <label>
          At most{" "}
          <input
            type="number"
            min={1}
            max={RULE_MAX_CAP}
            value={cap}
            onChange={(e) => setCap(e.target.value)}
            aria-invalid={!capValid}
            className="narrow"
          />{" "}
          in any 24 hours
        </label>
        {!capValid && <p className="small error-text">Choose 1 to {RULE_MAX_CAP}.</p>}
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
      {init && <p className="muted small">Saving replaces the current rule; its history stays.</p>}
      <div className="form-actions">
        <button type="submit" disabled={!valid || busy}>
          {init ? "Replace rule" : "Save rule"}
        </button>
        <button type="button" className="secondary" onClick={props.onCancel}>
          Cancel
        </button>
      </div>
    </form>
  );
}

/** One line: what the rule allows and how much it was used. */
export function RuleSummary({ r }: { r: Rule }) {
  return (
    <span className="small">
      {r.kinds.map((k) => KIND_LABEL[k]).join(" and ")} · {r.categories.map((c) => CATEGORY_LABEL[c]).join(", ")} · in{" "}
      {r.scopes.map((s) => scopeLabel(s, r.agent_id)).join(", ")}
      {r.scopes.includes("user") && <> <span className="chip sens-restricted">reaches all agents</span></>} ·{" "}
      <span title="Approvals in the last 24 hours, undone ones included">
        {r.approved_24h}/{r.daily_cap} in 24 h
      </span>
      {r.expires_at && <> · until {new Date(r.expires_at).toLocaleString()}</>}
      {r.last_used_at ? <> · last used {formatTime(r.last_used_at)}</> : <> · not used yet</>}
    </span>
  );
}
