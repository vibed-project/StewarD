# Typed entries: templates, custom schemas, checks and comparators

Normative sources: [ADR-0009](../docs/adr/ADR-0009-typed-values-and-templates.md),
[ADR-0010](../docs/adr/ADR-0010-boundary-comparators.md),
[ADR-0012](../docs/adr/ADR-0012-outcome-checks-in-the-ledger.md). Status: M3 draft.

## Entry shape

A typed entry keeps `value.text`: the statement as the user would say
it, which is what agents read first. It adds a `schema` and, where the
form needs it, `value.data`:

```json
{
  "category": "boundary",
  "key": "git",
  "value": {
    "text": "Never push to main or release branches.",
    "data": { "actions": ["git.push:main", "git.push:release/*"] }
  },
  "schema": { "template": "forbidden_actions" }
}
```

| `schema` | Meaning |
|---|---|
| `null` | Free text (M1/M2 entries). Never checked or compared. |
| `{"template": "<name>"}` | A built-in template, below. `value.data` is required and validated against the template's data schema. |
| `{"json_schema": {...}}` | A custom JSON Schema (draft 2020-12). See [Custom schemas](#custom-schemas). |

Typed entries are allowed in the `expectation` and `boundary` categories
only. Other categories stay free text in M3.

`value.data` is validated on every write: by the user, through the API,
and when a proposal is approved. Invalid data is rejected with
`invalid`.

## Templates

### `checklist` (expectation)

A definition of done.

```json
{ "items": [ { "id": "tests", "text": "Tests pass" }, { "id": "docs", "text": "Docs updated" } ] }
```

- `items`: 1..50. `id`: `^[a-z][a-z0-9_.-]{0,63}$`, unique. `text`: 1..256 characters.
- **Check result:** `{ "done": ["tests", "docs"] }`, an array of unique
  item ids.
- **Outcome:** `pass` if every item id is in `done`. Otherwise `fail`,
  with one error per missing item, for example
  `missing item "docs" (Docs updated)`.
  Unknown ids in `done` are errors too.

### `forbidden_actions` (boundary)

Actions an agent must never take.

```json
{ "actions": ["git.push:main", "email.send"] }
```

- `actions`: 1..100 unique strings matching `^[a-z][a-z0-9_.:/*-]{0,127}$`.
  StewarD treats them as opaque identifiers. Agents interpret them,
  together with `value.text`.
- Not checkable: `check_outcome` applies to expectations only.
- **Comparator:** A is at least as strict as B if A's set ⊇ B's set.

### `numeric_limit` (expectation or boundary)

```json
{ "metric": "pr.changed_lines", "unit": "lines", "bound": "max", "value": 400 }
```

- `metric`: `^[a-z][a-z0-9_.-]{0,63}$`. `unit`: 1..32 characters. `bound`:
  `max` or `min`. `value`: a finite number.
- **Check result** (expectation): `{ "value": <number> }`.
  - **Outcome:** `pass` if `value ≤ limit` (`max`) or `value ≥ limit` (`min`).
  - **Error:** `412 lines is above the maximum of 400`.
- **Comparator** (boundary): only between limits with the same `metric`,
  `unit` and `bound`. With `max`, the lower value is stricter; with
  `min`, the higher value is stricter. Equal values are equally strict.

## Custom schemas

`{"json_schema": S}` lets a user write their own contract.

| Category | `value.data` | `S` validates |
|---|---|---|
| expectation | must be absent | the **check result**: `check_outcome` passes if the result validates against `S` |
| boundary | required | `value.data`. Custom boundaries are never compared. |

Limits for `S`:
- at most 16 KiB of JSON;
- nesting depth ≤ 32;
- `$ref` only to local `#/$defs/...` (no remote references);
- `$schema`, if given, must be draft 2020-12.

A schema that does not compile is rejected with `invalid`.

## Checks

`check_outcome(expectation_id, result)` takes a typed expectation the
agent can see under its grant, and checks `result` against it.

- The result body is never stored.
- A free-text expectation returns `not_checkable`.
- `result` is at most 64 KiB of JSON.
- Errors are human-readable. At most 20 are returned; for templates the
  error count is exact. For custom schemas the validator reports the
  first failure, so a failed check has exactly one error.

## Comparators in merge

See [merge-rules.md](merge-rules.md#typed-boundaries). Summary:

- Boundaries with the same key, the same comparable template, and data
  that the comparator can order are merged to the strictest one. The
  others are listed in its `tightened` array.
- Everything else is delivered in full, as before.
- If several are equally strict, the one at the strongest scope is
  delivered.

### Comparator test matrix (table-driven)

1. `forbidden_actions` user {a,b}, agent {a}: deliver user; agent tightened.
2. `forbidden_actions` user {a}, agent {a,b}: deliver agent; user tightened.
3. `forbidden_actions` user {a,b}, agent {a,c}: incomparable, deliver both.
4. Equal sets at user and agent: deliver agent (stronger scope); user tightened.
5. `numeric_limit` max 400 (user) vs max 600 (agent): deliver user.
6. `numeric_limit` min 2 (user) vs min 3 (agent): deliver agent.
7. `numeric_limit` with a different metric, unit or bound: deliver both.
8. Different templates under the same key: deliver both.
9. Typed and free text under the same key: deliver both.
10. Custom-schema boundaries: never compared, deliver all.
11. Three scopes in a chain (org ⊇ user ⊇ agent): deliver org; the other two tightened.
12. Three scopes where no single one is strictest (org {a}, user {b},
    agent {a,b}): deliver agent; org and user tightened.
13. Three scopes with no maximum (org {a}, user {b}, agent {c}): deliver all.
14. Expectations and other categories are never merged by comparators.
