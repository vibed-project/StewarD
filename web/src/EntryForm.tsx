import { TEMPLATES, TYPED_CATEGORIES } from "./types";
import type { Category, Entry, EntryDraft, EntryInput, Sensitivity, TemplateName } from "./types";

// The entry form and the typed editor (spec/templates.md). Used by the
// profile and by the proposals inbox, where the user edits an agent's draft.

type ScopeKind = "user" | "workspace" | "agent" | "org" | "team";
/** Org and team entries have one scope each and are never restricted (spec/shared-mode.md). */
const isSharedKind = (k: ScopeKind) => k === "org" || k === "team";
export type Form = "free" | TemplateName | "custom";

interface Item {
  id: string;
  text: string;
}

export interface Draft {
  scopeKind: ScopeKind;
  scopeId: string;
  category: Category;
  key: string;
  text: string;
  sensitivity: Sensitivity;
  form: Form;
  items: Item[];
  /** forbidden_actions: one action per line. */
  actions: string;
  limit: { metric: string; unit: string; bound: "max" | "min"; value: string };
  /** custom: the JSON Schema, and for boundaries the data, as text. */
  schemaText: string;
  dataText: string;
}

const blankTyped = {
  form: "free" as Form,
  items: [{ id: "", text: "" }],
  actions: "",
  limit: { metric: "", unit: "", bound: "max" as const, value: "" },
  schemaText: '{\n  "type": "object"\n}',
  dataText: "{}",
};

export const emptyDraft = (category: Category, scopeKind: ScopeKind = "user"): Draft => ({
  scopeKind,
  scopeId: "",
  category,
  key: "",
  text: "",
  sensitivity: "normal",
  ...blankTyped,
});

type Source = Pick<Entry, "scope" | "category" | "key" | "value" | "sensitivity"> & { schema?: Entry["schema"] };

const asObj = (v: unknown): Record<string, unknown> => (v && typeof v === "object" ? (v as Record<string, unknown>) : {});

export function draftFrom(e: Source): Draft {
  const [kind, ...rest] = e.scope.split(":");
  const d: Draft = {
    ...emptyDraft(e.category),
    scopeKind: (kind === "workspace" || kind === "agent" || kind === "org" || kind === "team" ? kind : "user") as ScopeKind,
    scopeId: rest.join(":"),
    key: e.key ?? "",
    text: e.value.text,
    sensitivity: e.sensitivity,
  };
  const schema = asObj(e.schema);
  const data = asObj(e.value.data);
  if (typeof schema.template === "string" && schema.template in TEMPLATES) {
    d.form = schema.template as TemplateName;
    if (d.form === "checklist" && Array.isArray(data.items)) {
      d.items = data.items.map((i) => ({ id: String(asObj(i).id ?? ""), text: String(asObj(i).text ?? "") }));
    } else if (d.form === "forbidden_actions" && Array.isArray(data.actions)) {
      d.actions = data.actions.map(String).join("\n");
    } else if (d.form === "numeric_limit") {
      d.limit = {
        metric: String(data.metric ?? ""),
        unit: String(data.unit ?? ""),
        bound: data.bound === "min" ? "min" : "max",
        value: data.value === undefined ? "" : String(data.value),
      };
    }
  } else if ("json_schema" in schema) {
    d.form = "custom";
    d.schemaText = JSON.stringify(schema.json_schema, null, 2);
    d.dataText = e.value.data === undefined ? "{}" : JSON.stringify(e.value.data, null, 2);
  }
  return d;
}

/** Forms offered for a category. */
export function formsFor(c: Category): Form[] {
  if (!TYPED_CATEGORIES.includes(c)) return ["free"];
  const t = (Object.keys(TEMPLATES) as TemplateName[]).filter((n) => TEMPLATES[n].categories.includes(c));
  return ["free", ...t, "custom"];
}

export const FORM_LABEL: Record<Form, string> = {
  free: "Free text",
  checklist: TEMPLATES.checklist.label,
  forbidden_actions: TEMPLATES.forbidden_actions.label,
  numeric_limit: TEMPLATES.numeric_limit.label,
  custom: "Custom JSON Schema",
};

function parseJSON(text: string, what: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    throw new Error(`${what} is not valid JSON`);
  }
}

/** Builds the API input. Throws an Error with a readable message if the draft is incomplete. */
export function toInput(d: Draft): EntryInput {
  const bare = d.scopeKind === "user" || isSharedKind(d.scopeKind);
  const scope = bare ? d.scopeKind : `${d.scopeKind}:${d.scopeId.trim()}`;
  if (!d.text.trim()) throw new Error("Write the statement as text first");
  if (isSharedKind(d.scopeKind) && d.sensitivity === "restricted") {
    throw new Error(`${d.scopeKind === "org" ? "Org" : "Team"} entries cannot be restricted`);
  }
  if (!bare && !/^[A-Za-z0-9_.:-]{1,128}$/.test(d.scopeId.trim())) {
    throw new Error(`Enter a ${d.scopeKind} id`);
  }
  const input: EntryInput = { scope, category: d.category, value: { text: d.text }, sensitivity: d.sensitivity, schema: null };
  if (d.key.trim()) input.key = d.key.trim();
  switch (d.form) {
    case "checklist": {
      const items = d.items.filter((i) => i.id.trim() || i.text.trim()).map((i) => ({ id: i.id.trim(), text: i.text.trim() }));
      if (items.length === 0) throw new Error("Add at least one checklist item");
      if (items.some((i) => !i.id || !i.text)) throw new Error("Every checklist item needs an id and a text");
      input.schema = { template: "checklist" };
      input.value.data = { items };
      break;
    }
    case "forbidden_actions": {
      const actions = d.actions.split("\n").map((a) => a.trim()).filter(Boolean);
      if (actions.length === 0) throw new Error("Add at least one forbidden action");
      input.schema = { template: "forbidden_actions" };
      input.value.data = { actions };
      break;
    }
    case "numeric_limit": {
      const value = Number(d.limit.value);
      if (!d.limit.metric.trim() || !d.limit.unit.trim()) throw new Error("A numeric limit needs a metric and a unit");
      if (d.limit.value.trim() === "" || !Number.isFinite(value)) throw new Error("The limit value must be a number");
      input.schema = { template: "numeric_limit" };
      input.value.data = { metric: d.limit.metric.trim(), unit: d.limit.unit.trim(), bound: d.limit.bound, value };
      break;
    }
    case "custom": {
      input.schema = { json_schema: parseJSON(d.schemaText, "The schema") };
      // For a custom expectation the schema is the result contract and has no data.
      if (d.category === "boundary") input.value.data = parseJSON(d.dataText, "The data");
      break;
    }
  }
  return input;
}

export function draftProblem(d: Draft): string {
  try {
    toInput(d);
    return "";
  } catch (e) {
    return e instanceof Error ? e.message : String(e);
  }
}

export function EntryForm(props: {
  draft: Draft;
  onChange: (d: Draft) => void;
  onSave: () => void;
  onCancel: () => void;
  saveLabel?: string;
  /** Proposals: the user may not change category when editing an agent's draft. */
  note?: string;
}) {
  const { draft: d, onChange } = props;
  const set = <K extends keyof Draft>(k: K, v: Draft[K]) => onChange({ ...d, [k]: v });
  const shared = isSharedKind(d.scopeKind);
  const needsId = d.scopeKind !== "user" && !shared;
  const problem = draftProblem(d);
  const forms = formsFor(d.category);
  return (
    <form
      className="entry-form"
      onSubmit={(ev) => {
        ev.preventDefault();
        if (!problem) props.onSave();
      }}
    >
      <textarea
        autoFocus
        rows={2}
        maxLength={4096}
        placeholder="Write it the way you would tell a colleague."
        value={d.text}
        onChange={(e) => set("text", e.target.value)}
        aria-label="Entry text"
      />
      <div className="form-row">
        {shared ? (
          <span className="small">
            Applies to <strong>{d.scopeKind === "org" ? "everyone's agents in the org" : "the agents of every team member"}</strong>
          </span>
        ) : (
          <label>
            Applies to{" "}
            <select value={d.scopeKind} onChange={(e) => set("scopeKind", e.target.value as ScopeKind)}>
              <option value="user">All my agents</option>
              <option value="workspace">One workspace</option>
              <option value="agent">One agent</option>
            </select>
          </label>
        )}
        {needsId && (
          <input
            placeholder={d.scopeKind === "agent" ? "agent id, e.g. claude-code" : "workspace id"}
            value={d.scopeId}
            onChange={(e) => set("scopeId", e.target.value)}
            aria-label={d.scopeKind + " id"}
          />
        )}
        <label>
          Key{" "}
          <input
            placeholder="optional, e.g. tone"
            pattern="[a-z][a-z0-9_.\-]{0,63}"
            title="lowercase letters, digits, . _ -; starts with a letter"
            value={d.key}
            onChange={(e) => set("key", e.target.value)}
          />
        </label>
        <label>
          Sensitivity{" "}
          <select value={d.sensitivity} onChange={(e) => set("sensitivity", e.target.value as Sensitivity)}>
            <option value="normal">normal</option>
            <option value="public">public</option>
            {!shared && <option value="restricted">restricted</option>}
          </select>
        </label>
        {forms.length > 1 && (
          <label>
            Form{" "}
            <select value={d.form} onChange={(e) => set("form", e.target.value as Form)} aria-label="Form">
              {forms.map((f) => (
                <option key={f} value={f}>
                  {FORM_LABEL[f]}
                </option>
              ))}
            </select>
          </label>
        )}
      </div>
      <TypedFields draft={d} onChange={onChange} />
      <div className="form-actions">
        <button type="submit" disabled={!!problem} title={problem || undefined}>
          {props.saveLabel ?? "Save"}
        </button>
        <button type="button" className="secondary" onClick={props.onCancel}>
          Cancel
        </button>
        {problem ? (
          <span className="muted small">{problem}.</span>
        ) : (
          <span className="muted small">
            {props.note ?? "Entries with the same key merge across scopes; without a key they never collide."}
          </span>
        )}
      </div>
    </form>
  );
}

function TypedFields({ draft: d, onChange }: { draft: Draft; onChange: (d: Draft) => void }) {
  switch (d.form) {
    case "checklist":
      return (
        <fieldset className="typed">
          <legend>Checklist: an agent's result passes when every item is done</legend>
          {d.items.map((it, i) => (
            <div className="form-row" key={i}>
              <input
                aria-label={`Item ${i + 1} id`}
                placeholder="id, e.g. tests"
                pattern="[a-z][a-z0-9_.\-]{0,63}"
                value={it.id}
                onChange={(e) => onChange({ ...d, items: d.items.map((x, j) => (j === i ? { ...x, id: e.target.value } : x)) })}
              />
              <input
                className="grow"
                aria-label={`Item ${i + 1} text`}
                placeholder="e.g. Tests pass"
                maxLength={256}
                value={it.text}
                onChange={(e) => onChange({ ...d, items: d.items.map((x, j) => (j === i ? { ...x, text: e.target.value } : x)) })}
              />
              <button
                type="button"
                className="link danger"
                disabled={d.items.length === 1}
                onClick={() => onChange({ ...d, items: d.items.filter((_, j) => j !== i) })}
              >
                remove
              </button>
            </div>
          ))}
          <div>
            <button
              type="button"
              className="link"
              disabled={d.items.length >= 50}
              onClick={() => onChange({ ...d, items: [...d.items, { id: "", text: "" }] })}
            >
              Add item
            </button>
          </div>
        </fieldset>
      );
    case "forbidden_actions":
      return (
        <fieldset className="typed">
          <legend>Forbidden actions, one per line</legend>
          <textarea
            rows={3}
            aria-label="Forbidden actions"
            placeholder={"git.push:main\nemail.send"}
            value={d.actions}
            onChange={(e) => onChange({ ...d, actions: e.target.value })}
          />
          <span className="muted small">
            Lowercase identifiers. Agents read them together with the text. Where several scopes set this key, the
            strictest list wins.
          </span>
        </fieldset>
      );
    case "numeric_limit":
      return (
        <fieldset className="typed">
          <legend>Numeric limit</legend>
          <div className="form-row">
            <input
              aria-label="Metric"
              placeholder="metric, e.g. pr.changed_lines"
              value={d.limit.metric}
              onChange={(e) => onChange({ ...d, limit: { ...d.limit, metric: e.target.value } })}
            />
            <select
              aria-label="Bound"
              value={d.limit.bound}
              onChange={(e) => onChange({ ...d, limit: { ...d.limit, bound: e.target.value as "max" | "min" } })}
            >
              <option value="max">at most</option>
              <option value="min">at least</option>
            </select>
            <input
              aria-label="Value"
              inputMode="decimal"
              placeholder="400"
              size={8}
              value={d.limit.value}
              onChange={(e) => onChange({ ...d, limit: { ...d.limit, value: e.target.value } })}
            />
            <input
              aria-label="Unit"
              placeholder="unit, e.g. lines"
              size={10}
              value={d.limit.unit}
              onChange={(e) => onChange({ ...d, limit: { ...d.limit, unit: e.target.value } })}
            />
          </div>
        </fieldset>
      );
    case "custom":
      return (
        <fieldset className="typed">
          <legend>
            {d.category === "expectation"
              ? "JSON Schema an agent's result must match"
              : "JSON Schema, and the data it describes"}
          </legend>
          <textarea
            className="code"
            rows={6}
            aria-label="JSON Schema"
            spellCheck={false}
            value={d.schemaText}
            onChange={(e) => onChange({ ...d, schemaText: e.target.value })}
          />
          {d.category === "boundary" && (
            <textarea
              className="code"
              rows={3}
              aria-label="Data"
              spellCheck={false}
              value={d.dataText}
              onChange={(e) => onChange({ ...d, dataText: e.target.value })}
            />
          )}
          <span className="muted small">
            Draft 2020-12, at most 16 KiB, local $ref only.
            {d.category === "boundary" && " Custom boundaries are always delivered in full, never compared."}
          </span>
        </fieldset>
      );
    default:
      return null;
  }
}

/** One-line description of a typed entry's form, for rows and diffs. */
export function TypedSummary({ entry: e }: { entry: Source }) {
  const schema = asObj(e.schema);
  const data = asObj(e.value.data);
  if (schema.template === "checklist" && Array.isArray(data.items)) {
    return (
      <ul className="typed-summary checklist">
        {data.items.map((i) => {
          const it = asObj(i);
          return (
            <li key={String(it.id)}>
              <span className="box" aria-hidden="true">☐</span> {String(it.text)} <code className="muted">{String(it.id)}</code>
            </li>
          );
        })}
      </ul>
    );
  }
  if (schema.template === "forbidden_actions" && Array.isArray(data.actions)) {
    return (
      <div className="typed-summary">
        <span className="muted small">Forbidden:</span>{" "}
        {data.actions.map((a) => (
          <code key={String(a)} className="chip action">
            {String(a)}
          </code>
        ))}
      </div>
    );
  }
  if (schema.template === "numeric_limit") {
    return (
      <div className="typed-summary small">
        <code>{String(data.metric)}</code> {data.bound === "min" ? "≥" : "≤"} {String(data.value)} {String(data.unit)}
      </div>
    );
  }
  if ("json_schema" in schema) {
    return (
      <details className="typed-summary small">
        <summary className="muted">
          Custom JSON Schema{e.category === "expectation" ? " (agent results must match)" : ""}
        </summary>
        <pre>{JSON.stringify(schema.json_schema, null, 2)}</pre>
        {e.value.data !== undefined && <pre>{JSON.stringify(e.value.data, null, 2)}</pre>}
      </details>
    );
  }
  return null;
}

/** A short label for an entry's form, for chips. */
export function formLabel(e: Source): string {
  const schema = asObj(e.schema);
  if (typeof schema.template === "string" && schema.template in TEMPLATES) return FORM_LABEL[schema.template as TemplateName];
  if ("json_schema" in schema) return FORM_LABEL.custom;
  return "";
}

export type { EntryDraft };
