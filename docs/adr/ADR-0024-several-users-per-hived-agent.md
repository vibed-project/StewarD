# ADR-0024: Several users per hiveD agent

## Status
Accepted (2026-12-27). Amends
[ADR-0015](ADR-0015-hived-run-tokens.md), which allowed one binding of a
hiveD agent at a time, across all users, and left several users per
agent waiting for hiveD's on-behalf-of claim.

## Context
A colony agent in hiveD, such as one backed by mindD's profile lane,
works for many people. With one binding per agent, every Run read the
profile of whoever bound it first, so such an agent could not be bound
safely by anyone. hiveD's token contract now names the person a Run
acts for with two claims, `onBehalfOf` (their OIDC `sub`) and
`onBehalfOfIss` (their OIDC `iss`), always both (hiveD#63). StewarD
already identifies a person by `(iss, sub)`: a user's owner id is a hash
of the pair (ADR-0014).

## Decision
- **One binding per user.** A hiveD agent `(hive, colony, agent)` may
  have one binding that is not revoked per user, and any number of users
  may bind it. A user who binds an agent they already have bound gets
  409 `conflict`. The store's unique index moves from
  `(hive, colony, agent)` to `(hive, colony, agent, owner_id)`
  (SQLite 0011, Postgres 0013). Binding stays as before: the user does
  it in their own session, and it is approved at once.
- **A token that names a person selects that person's binding.** The
  owner is `UserOwnerID(onBehalfOfIss, onBehalfOf)`, and the binding is
  that owner's: the one not revoked, else their newest. The user's
  stored issuer and subject must also equal the claims. A person is
  never matched by subject alone, so the same `sub` at another issuer is
  another person.
- **No fallback.** A token naming a person who has no binding of the
  agent, or who is not a user, is an unknown credential, even if other
  users have bound the agent. Their binding is never used for someone
  else.
- **A token that names no one: unchanged while one user has it bound,
  refused once several have.** If exactly one user has a binding of the
  agent that is not revoked, a token without the claims selects it, as
  before. If none is active, the newest revoked binding answers, as
  before. If two or more users have an active binding, the token is an
  unknown credential: it cannot say whose profile to read, and any
  choice would hand one user's profile to Runs started for someone else.
- **Disabled, revoked and pending** apply to the selected binding as
  before (ADR-0015, ADR-0014).

## Options considered
- *For a token that names no one with several bindings, pick the
  oldest or newest binding.* Keeps such Runs working, but a second user
  binding the agent would silently redirect or keep reads to the wrong
  profile. Rejected: fail closed.
- *For a token that names no one, always refuse.* Simplest, but breaks
  every existing single-user binding as soon as StewarD is upgraded,
  before hiveD sends the claims. Rejected.
- *Key bindings by the subject alone.* Simpler matching, but two
  issuers can issue the same subject. Rejected; the stack identifies
  people by `(iss, sub)` everywhere.
- *A new column for the person on the binding.* Unneeded: the owner id
  already is the person.

## Consequences
- Once a second user binds an agent, its Runs that name no one get
  nothing. Operators should have hiveD send `onBehalfOf` before more
  than one user binds an agent; the UI and docs say so.
- Any user can bind any hiveD agent of a trusted hive. That reads
  nothing by itself: only tokens that name them, or a sole binding,
  reach their profile. But a user who binds an agent that another user
  relies on without the claims stops those Runs (they fail closed).
- `store.AccessReader.FindBinding` is replaced by `ListBindings`, which
  returns every binding of an agent across owners; the authenticator
  chooses.
