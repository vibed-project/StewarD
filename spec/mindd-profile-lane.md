# mindD profile lane

How mindD's profile lane reads a user's profile from StewarD and turns
it into mindD `PROFILE` items. Status: M5, specified. StewarD needs no
code for it beyond M4: the lane is mindD code (C5 in mindD's
context-layer plan) and talks to StewarD like any MCP client. StewarD
ships no client package for it.

User-authored profile entries are not stored in mindD; StewarD is their
source of truth (decision of 2026-11-29). mindD keeps only memory that
agents learned, and offers what concerns the user back as suggestions.

## Call

| | |
|---|---|
| Server | A shared StewarD ([shared-mode.md](shared-mode.md)) with `trusted_issuers` for the hive |
| Transport | MCP over HTTP at `<public_url>/mcp` ([mcp.md](mcp.md)) |
| Credential | `Authorization: Bearer <run token>`: a hiveD run token with `aud: steward`, which the caller sent to mindd-context, forwarded unchanged. mindD holds no StewarD key. A token minted for mindD (`aud: mindd`) or for a Tool is refused by StewarD, so the Keeper must mint one for StewarD, for example as a Tool credential with `runToken: {audience: steward}` |
| Tool | `resolve` with `{"purpose": ...}` |
| Workspace | None: mindD sends no `X-Steward-Workspace`, so `workspace:` entries are not delivered |
| When | At most once per Recall that runs the profile lane |

StewarD checks the token as in [access.md](access.md#hived-run-tokens-adr-0015)
and resolves for the owner of the matching binding, with that binding's
grant. The token decides whose profile is read; nothing mindD sends can
choose another user.

**Purpose.** `mindd recall: ` followed by the Recall's task hint, or, if
there is none, its query; trimmed and cut to 256 characters (StewarD's
limit). It is stored in the user's own ledger, where the user reads it,
so it should say what the profile was needed for.

**No cache across Recalls.** A result may serve the Recall that fetched
it, and nothing else. Revoking a grant, key or binding then applies to
the next Recall, as for every other client.

## Decisions

| `access.decision` | Lane result |
|---|---|
| `delivered` | One `PROFILE` item per entry, below |
| `pending`, `denied` | No items; a Recall warning with the decision and StewarD's `access.message` |
| No answer, a transport or MCP error, or an unknown credential (401) | No items; a Recall warning. The lane never falls back to anything else |

## Mapping

One `PROFILE` item per entry of the resolved view
([resolved-view.schema.json](resolved-view.schema.json)), in StewarD's
delivery order ([merge-rules.md](merge-rules.md#output-order)).

| Item field | From the resolved view |
|---|---|
| `ref` | `steward:<id>@<version>` |
| `kind` | `KIND_PROFILE` |
| `text` | `value.text` |
| `payload` | The entry as JSON: `id`, `version`, `scope`, `category`, `key`, `value` (with `data` for typed entries), `schema`, `shadowed`, `tightened` |
| `metadata` | `steward.category`, `steward.scope`, `steward.key` (if set), `steward.access_event_id` (the view's) |
| `lanes` | The profile lane only |
| `origin` | source `steward` |
| `score`, times, `derived_from` | Not set: StewarD does not rank entries against passages, and the view carries no times |

**Boundaries stay apart.** Items with `steward.category = boundary` are
hard constraints. mindD does not rerank, merge, summarize or shorten
them, and the budget never drops them: if they do not fit, the Recall
says so in a warning. The other categories may be trimmed by the
budget, from the end of the delivery order.

**Shadowed and tightened entries** are not delivered by StewarD and get
no items; their ids are in the payload of the entry that replaced them.

## What mindD does not do with profile items

- Store them, or their payload, in any mindD namespace, or index or
  embed them.
- Derive learned memory from them. Learned memory comes from session
  content only.
- Show one subject's items to another. StewarD guarantees this per
  token; mindD must not mix items across Recalls.

What an agent learns about the user can be offered back with StewarD's
`propose_update` ([proposals.md](proposals.md)), with the same token:
the user approves or rejects it in StewarD.

## Ledger

Each `resolve` adds one record to the user's ledger
([ledger.md](ledger.md)): `agent_id` the binding's agent,
`client = "hived:<agent>@<agentVersion>"`, `session_id` the Run id,
`purpose` as sent, and the `{id, version}` of every delivered entry,
never its text. A denied or pending read is recorded too. The user sees
it on **Who read what**.

## Whose profile: one user per binding until hiveD sends `onBehalfOf`

In M4 a hiveD agent `(hive, colony, agent)` has at most one active
binding, across all users, so every Run of that agent reads the profile
of the user who bound it. A mindD agent that serves several users would
therefore read one user's profile for all of them.

Until multi-user bindings exist, **mindD enables the lane only for an
agent that acts for one user**, who binds it in StewarD. Multi-user
bindings (one binding per user, chosen by the token's `onBehalfOf`
claim; [ADR-0015](../docs/adr/ADR-0015-hived-run-tokens.md) is to be
amended) wait for hiveD to agree on the claim's name and value, and
come once it does (no milestone yet). mindD's acceptance test, two users asking the same
question and each getting only their own profile and ledger record,
needs them.

## Security notes

- The run token mindd-context forwards is minted for StewarD (`aud:
  steward`), so it works at StewarD and nowhere else, and a token meant
  for mindD itself (`aud: mindd`) is refused at StewarD. Whoever holds
  the forwarded token, mindD included, can read the profile with it
  until it expires. That is accepted: run tokens live at most an hour
  (5 minutes when the Tool Broker mints them), and the user's grant
  limits what any holder reads.
- Restricted entries reach mindD only if the user's grant for that
  agent includes them. Because mindD stores no profile items, they
  leave mindD with the Recall.
