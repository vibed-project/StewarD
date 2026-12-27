# Access: client keys, grants, decisions, admin token

Normative sources:
[ADR-0006](../docs/adr/ADR-0006-local-client-keys.md) (client keys),
[ADR-0007](../docs/adr/ADR-0007-grants-and-consent.md) (grants and the decision),
[ADR-0008](../docs/adr/ADR-0008-local-admin-token.md) (admin token),
[ADR-0014](../docs/adr/ADR-0014-shared-mode-identity-and-sessions.md) and
[ADR-0015](../docs/adr/ADR-0015-hived-run-tokens.md) (shared mode),
[ADR-0022](../docs/adr/ADR-0022-policy-decision-point.md) (policy decision point, option). Status: M4.

Shared mode (users, sessions, owners, roles) is in
[shared-mode.md](shared-mode.md). This file covers agents in both modes.

## Client key

| | |
|---|---|
| Format | `stwd_` + base32 (RFC 4648 alphabet, lowercase, no padding) of 32 random bytes, 57 characters in all |
| Stored | `key_hash = lower_hex(SHA-256(key as UTF-8))`; the key itself is never stored |
| Fingerprint | first 16 characters of `key_hash` (`a1b2c3d4e5f60718`); UIs may show it in groups of 4 (`a1b2-c3d4-e5f6-0718`) |
| States | `pending` → `approved` → `revoked`; also `pending` → `revoked`. Revoked keys stay revoked. |
| Bound to | exactly one `agent_id` |

### ClientKey record

| Field | Type | Notes |
|---|---|---|
| id | string (ULID) | |
| owner_id | string | |
| agent_id | string | Slug, `profile.ValidID` |
| fingerprint | string | 16 hex characters |
| status | `pending` \| `approved` \| `revoked` | |
| origin | `stdio` \| `issued` \| `hived` | `stdio`: minted on first connect (local mode only); `issued`: created by the user (CLI or UI); `hived`: a hiveD agent binding, no secret |
| hived | object or absent | `{hive, colony, agent}`, only for origin `hived` |
| client | string | Last self-reported client name, for display only |
| created_at, approved_at?, revoked_at?, last_used_at? | RFC 3339 | |

### Key file (stdio)

- Default path: `<config dir>/steward/keys/<agent_id>.key`. The config
  dir is `$XDG_CONFIG_HOME`, or on macOS
  `~/Library/Application Support`, or otherwise `~/.config`. Override it
  with `--key-file PATH`.
- Contents: the key followed by a newline. Mode 0600, directory 0700.
  Created with `O_EXCL`.
- At startup, `stewardd mcp`:
  - creates a key if the file is missing;
  - registers the key as `pending` if its hash is unknown;
  - then logs the fingerprint and status to stderr.
- A file with a different mode, or contents that do not parse, is an
  error. It is not replaced.

### HTTP

`Authorization: Bearer stwd_...` on every `/mcp` request. The agent id
is the key's `agent_id`. `X-Steward-Agent` is ignored for identity, and
`X-Steward-Workspace` still selects the workspace. A request with no key
or an unknown key is answered normally, with a `denied` decision. It
never registers a key.

### Shared mode (ADR-0014)

- Keys are only `issued` (by the signed-in user) or `hived`. There is no
  stdio minting; `stewardd mcp --remote` sends the key file's key as the
  bearer and never creates one.
- The owner is the owner of the key, found by `key_hash`, which is
  unique across owners.
- A request with no key or an unknown key gets a `denied` decision that
  is recorded in no ledger (there is no owner to record it for).
- A disabled user's keys and bindings are treated as `revoked`.

### hiveD run tokens (ADR-0015)

A bearer value starting with `v4.public.` is a run token, accepted only
in shared mode with `trusted_issuers` configured. It may be up to 8 KiB
(other keys up to 256 bytes); a longer one is malformed. StewarD
verifies it against the configured keys and fetches nothing.

| Check | Required |
|---|---|
| footer `kid` | names a key of the configured hive |
| signature | Ed25519 by that key |
| `iss` | `hived-keeper` |
| `use` | `run` |
| `hive` | the configured hive |
| `exp`, `nbf` | `nbf <= now + 60 s`, `now - 60 s < exp` |
| `colony`, `agent`, `run` | present; `colony` and `agent` match `profile.ValidID` |
| `aud` | the JSON string `steward`. A missing `aud`, a list (even `["steward"]`) and any other value, such as `hived`, `vibed`, `mindd` or `tool:<colony>/<tool>`, are refused |
| `onBehalfOf`, `onBehalfOfIss` | both or neither; one without the other is refused |
| binding | an `approved` key with origin `hived` and `hived = {hive, colony, agent}` from the claims, chosen as below (ADR-0024) |
| `onBehalfOf`, `onBehalfOfIss` (optional) | if present, equal the binding owner's OIDC `sub` and `iss` |

Which binding a token selects, among the bindings of its
`(hive, colony, agent)`:

| Token | Bindings | Selected |
|---|---|---|
| names a person (`onBehalfOfIss`, `onBehalfOf`) | that person has one | theirs: the one not revoked, else their newest. Owner `= UserOwnerID(onBehalfOfIss, onBehalfOf)` |
| names a person | that person has none, or is not a user | none: unknown credential, whatever other users have bound |
| names no one | exactly one is not revoked | that one |
| names no one | none is active | the newest revoked one (so the read is `revoked`), or none if never bound |
| names no one | two or more are not revoked, of different users | none: unknown credential |

A token failing a check is an unknown credential, except a matching but
`pending` or `revoked` binding, which is treated like a key in that
state. The access event records the binding's key id, `session_id =
run` and `client = "hived:<agent>@<agentVersion>"` (`hived:<agent>`
without a version), in place of what the client reported.

### SPIFFE option (ADR-0021)

Off unless the configuration has a `spiffe` block. Then:

| Rule | |
|---|---|
| Configuration | `spiffe.trust_domain` (a trust domain name), `spiffe.listen` (host:port, not `listen`), `spiffe.socket` (Workload API address; default `$SPIFFE_ENDPOINT_SOCKET`). `trusted_issuers[].spiffe_id` is a SPIFFE ID in the trust domain, used once, and needs the `spiffe` block. At least one trusted issuer must have one. |
| Start-up | waits up to 30 s for StewarD's first X.509-SVID, which must be in the trust domain; otherwise `serve` exits with an error |
| Listener | TLS 1.3, server certificate: the current SVID (rotations apply to the next handshake); client certificate required, verified against the trust domain's bundle, and its SPIFFE ID must be a configured `spiffe_id`. Anything else fails the handshake. |
| Routes | `/mcp`, `GET /healthz`, `GET /readyz`; everything else 404 |
| Peer | taken from the verified client certificate by the listener; a request header of the same name is replaced. The main listener ignores it. |

A run token's acceptance then also depends on the listener:

| Credential | Main listener | mTLS listener, peer P |
|---|---|---|
| run token of a hive with `spiffe_id` S | unknown | accepted if P = S, else unknown |
| run token of a hive without `spiffe_id` | as above | unknown |
| client key | as above | unknown |

All other run token checks are unchanged. The access event is recorded
as for any run token; the peer is logged, not recorded.

A user binds a hiveD agent with `POST /v1/agents/hived` (or the Agents
page): an approved key with origin `hived`, and the default grant if the
agent has none. The hive must have a trusted issuer (else 400
`invalid`). A binding holds no secret: its `key_hash` is random, so no
presented key matches it, and a token finds its binding by
`(hive, colony, agent)` and the person it names, as above. Each user
has at most one binding of a hiveD agent that is not revoked (409
`conflict` for a second); other users may bind the same agent, and once
a user's binding is revoked, that user can bind it again.

## Grant

| Field | Type | Notes |
|---|---|---|
| id | string (ULID) | |
| owner_id, agent_id | string | |
| categories | array of category, non-empty, no duplicates | Always contains `boundary` |
| scopes | array of scope pattern, non-empty, no duplicates | See below |
| include_restricted | boolean | Default `false` |
| expires_at | RFC 3339 or null | Must be in the future when the grant is created |
| created_at | RFC 3339 | |
| revoked_at | RFC 3339 or null | |

- Grants are immutable. An update revokes the old grant and creates a
  new one in the same transaction.
- An agent has at most one active grant. Active means
  `revoked_at IS NULL` and (`expires_at` is null or `now < expires_at`).
- The default grant: all five categories;
  `[org, team, user, workspace:*, agent]`; `include_restricted: false`;
  no expiry.

### Scope patterns

| Pattern | Matches |
|---|---|
| `org`, `team`, `user` | that scope |
| `workspace:*` | any workspace scope (the resolve still only considers the caller's workspace) |
| `workspace:<id>` | that workspace |
| `agent` | `agent:<caller agent_id>` |

## Grant filter (before merge)

An entry is a candidate for an approved caller with active grant `g`
when all of the following hold:

1. it is not deleted;
2. its scope is one the resolve considers (merge-rules.md);
3. its scope matches a pattern in `g.scopes`;
4. its category is in `g.categories`, or it is a `boundary`, or its
   sensitivity is `public`;
5. its sensitivity is not `restricted`, or `g.include_restricted` is
   true.

The candidates are then merged as in merge-rules.md.

### Test matrix (table-driven)

1. Category not granted: excluded.
2. Boundary with the category list missing `boundary`: still included.
   (The list cannot be saved without it; the filter also guarantees it.)
3. Public entry in an ungranted category, granted scope: included.
4. Public entry in an ungranted scope: excluded.
5. Restricted without `include_restricted`: excluded. With it: included.
6. Restricted entry with `include_restricted` but in an ungranted
   category: excluded (sensitivity is one value, so a restricted entry
   is never public). A restricted boundary still needs
   `include_restricted`.
7. `workspace:*` matches the caller's workspace; `workspace:a` does not
   match `workspace:b`.
8. `agent` matches only the caller's own agent scope.
9. An ungranted stronger-scope entry does not shadow a granted weaker
   one.
10. Expired or revoked grant: not active.

## Decision

| Condition, checked in this order | `decision` | `identity_verified` | Entries | `grant_id` |
|---|---|---|---|---|
| No key, unknown key, key bound to another agent, revoked key | `denied` | false | none | null |
| Key `pending` | `pending` | false | none | null |
| Key `approved`, no active grant | `denied` | true | none | null |
| Key `approved`, active grant | `delivered` | true | filtered and merged | grant id |

The decision is taken inside the transaction that appends the access
event. Every resolve and resource read appends exactly one event,
whatever the decision. The one exception is shared mode with no key or
an unknown key: there is no owner whose ledger could record it, so it is
logged by the server (without the presented value) and not recorded.

## Policy decision point (option, ADR-0022)

Off by default. Without `pdp` in the configuration (shared mode only),
StewarD makes no authorization call and nothing below applies: views
and events carry no `withheld` field.

With it, a `delivered` read asks the PDP before it returns entries,
inside the same transaction, after the grant filter and merge. Nothing
else asks: not a `pending` or `denied` read, not an empty one, not
`check_outcome`, `propose_update` or `request_access`.

**Requests.** One AuthZEN evaluation per category and scope among the
merged entries, sent as one batch evaluation (`POST
<url>/access/v1/evaluations`), or one by one (`POST
<url>/access/v1/evaluation`) with `batch: false`:

| Part | Value |
|---|---|
| `subject` | `{type: "agent", id: <agent_id>, properties: {owner_id, key_fingerprint, user: {iss, sub}, hived?: {hive, colony, agent, run}, spiffe_id?}}`; `spiffe_id` is the mTLS peer's verified SPIFFE ID, only on the SPIFFE listener (ADR-0021) |
| `action` | `{name: "read"}` |
| `resource` | `{type: "steward_entries", id: "<category>@<scope>", properties: {category, scope}}`, for example `context@user`, `style@agent:codex` |
| `context` | none |

The subject holds only what StewarD verified: the approved key, its
owner and the user's OIDC issuer and subject, and for a hiveD binding
the Run from the verified token. The purpose, the client name and other
values the caller chose are never sent. With `token_file`, requests
carry `Authorization: Bearer <token>`.

**Answers.**

| PDP answer | Read |
|---|---|
| every group allowed | `delivered` as without a PDP |
| some groups denied, no boundary among them | `delivered` without those entries; `withheld` lists their category and scope in the view, and in the event also their `{id, version}` and the reason |
| a `boundary` group denied | `denied`: no entries, `grant_id` null, every group in `withheld`. An agent must not work without its boundaries |
| no answer within `timeout`, a status other than 200, an answer that does not parse or has the wrong number of decisions | `denied` as above, every group with the reason "the organization's policy decision point did not answer"; logged as a warning |

The PDP can only remove: it is asked only about entries the grant
already allows, and an allowed group is delivered exactly as merged (a
withheld entry does not let a weaker one it shadowed through). The
reason recorded is the answer's `context.reason_user` (a string, or a
map by language, `en` first), cut to 256 characters, else "denied by
the organization's policy".

**Cache.** With `cache_ttl` above 0, definite answers are kept for that
long, keyed by the whole request; failures are never cached. A change
in the PDP applies within `cache_ttl`.

## Access request

| Field | Type | Notes |
|---|---|---|
| id | string (ULID) | |
| owner_id, agent_id | string | |
| key_id | string | The key that made the request |
| categories | array of category, non-empty | |
| reason | string, 1..256 characters, not blank | |
| status | `open` \| `approved` \| `rejected` \| `superseded` | |
| created_at, decided_at? | RFC 3339 | |

- An agent has at most one `open` request. A new one supersedes it.
- Requests from revoked or unknown keys are refused.
- Approving creates the grant: the active grant (or the default scopes)
  with the requested categories added. If the key was pending, it is
  approved in the same transaction.

## Admin token (local mode only)

- Format: `stwa_` + base32 of 32 random bytes, stored in
  `<directory of the database>/admin.token` with mode 0600.
- Required on every `/v1` request except `POST /v1/session`, as
  `Authorization: Bearer` or in the cookie `steward_admin`. Missing or
  wrong: 401 `unauthorized`.
- `POST /v1/session {"token": "..."}`: a valid token gives 204 and sets
  the cookie `steward_admin=<token>; HttpOnly; SameSite=Strict; Path=/`.
  A wrong token gives 401.
- `DELETE /v1/session` clears the cookie.
