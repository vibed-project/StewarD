// Mirrors spec/profile.schema.json, spec/ledger.md and spec/openapi.yaml.

export const CATEGORIES = ["boundary", "style", "preference", "expectation", "context"] as const;
export type Category = (typeof CATEGORIES)[number];
export type Sensitivity = "public" | "normal" | "restricted";

export interface Entry {
  id: string;
  owner_id: string;
  scope: string;
  category: Category;
  key?: string;
  value: { text: string; data?: unknown };
  /** null for free text; {template} or {json_schema} for typed entries (spec/templates.md). */
  schema: null | { template: string } | { json_schema: unknown };
  sensitivity: Sensitivity;
  source: string;
  version: number;
  created_at: string;
  updated_at: string;
  deleted_at?: string;
}

export interface EntryInput {
  scope: string;
  category: Category;
  key?: string;
  value: { text: string; data?: unknown };
  schema?: Entry["schema"];
  sensitivity: Sensitivity;
  version?: number;
}

export interface EntryRef {
  id: string;
  version: number;
}

export type Decision = "delivered" | "pending" | "denied";

export interface AccessEvent {
  id: string;
  seq: number;
  ts: string;
  agent_id: string;
  identity_verified: boolean;
  /** Absent on M1 records, which were all deliveries, and on checks. */
  decision?: Decision;
  key_id?: string;
  /**
   * "check" for check_outcome records (ADR-0012); "export" for the owner's
   * own exports (ADR-0017), whose agent_id is OWNER_AGENT. Absent on reads.
   */
  kind?: "check" | "export" | "forget" | "import";
  /** Import records only: the head of the chain that came with the file. */
  import_head?: { owner_id: string; seq: number; hash: string };
  outcome?: "pass" | "fail";
  error_count?: number;
  /**
   * Reads only, and only with a policy decision point (ADR-0022): what the
   * organization's policy kept back, and why.
   */
  withheld?: { category: Category; scope: string; entries: EntryRef[]; reason: string }[];
  client: string;
  session_id: string;
  workspace_id: string;
  purpose: string;
  entries: EntryRef[];
  grant_id: string | null;
  prev_hash: string;
  hash: string;
}

/** agent_id of the owner's own records (exports). */
export const OWNER_AGENT = "@owner";

export interface VerifyResult {
  ok: boolean;
  count: number;
  head?: { seq: number; hash: string };
  broken_seq?: number;
  reason?: string;
}

export interface ClientKey {
  id: string;
  agent_id: string;
  fingerprint: string;
  status: "pending" | "approved" | "revoked";
  origin: "stdio" | "issued" | "hived";
  client: string;
  /** Only for origin hived: the hiveD agent this key binds (ADR-0015). */
  hived?: { hive: string; colony: string; agent: string };
  created_at: string;
  approved_at?: string;
  revoked_at?: string;
  last_used_at?: string;
}

export interface Grant {
  id: string;
  owner_id: string;
  agent_id: string;
  categories: Category[];
  scopes: string[];
  include_restricted: boolean;
  expires_at: string | null;
  created_at: string;
  revoked_at: string | null;
  active: boolean;
}

export interface GrantInput {
  categories?: Category[];
  scopes?: string[];
  include_restricted?: boolean;
  expires_at?: string | null;
}

export interface AccessRequest {
  id: string;
  agent_id: string;
  key_id: string;
  categories: Category[];
  reason: string;
  status: "open" | "approved" | "rejected" | "superseded";
  created_at: string;
  decided_at?: string;
}

export type AgentStatus = "approved" | "pending" | "revoked" | "unknown";

export interface Agent {
  agent_id: string;
  status: AgentStatus;
  keys: ClientKey[];
  active_grant?: Grant;
  open_request?: AccessRequest;
  clients: string[];
  reads: number;
  attempts: number;
  checks: number;
  pending_proposals: number;
  first_seen: string;
  last_seen: string;
  identity_verified: boolean;
}

/** Scope patterns in the default grant (spec/access.md). */
export const DEFAULT_SCOPES = ["org", "team", "user", "workspace:*", "agent"];

export const CATEGORY_LABEL: Record<Category, string> = {
  boundary: "Boundaries",
  style: "Style",
  preference: "Preferences",
  expectation: "Expectations",
  context: "Context",
};

export const CATEGORY_HINT: Record<Category, string> = {
  boundary: "Hard constraints agents must never cross. Stronger scopes can add boundaries, never remove them.",
  style: "How agents should talk to you: tone, language, length, format.",
  preference: "What you like or dislike.",
  expectation: "Outcome contracts: what done means for an agent or task.",
  context: "Stable facts you choose to share, such as role or time zone.",
};

/** Scopes M1 lets the user write (spec/openapi.yaml). */
/** A signed-in user of a shared StewarD (spec/shared-mode.md). */
export interface User {
  owner_id: string;
  name: string;
  /** The user's teams, sorted (M9, ADR-0023). */
  team_ids: string[];
  /** @deprecated since M9: the team when team_ids has exactly one. */
  team_id: string | null;
  /** org_admin, team_admin:<team> */
  roles: string[];
  disabled: boolean;
  created_at: string;
  last_login_at: string;
}

export interface Me {
  mode: "local" | "shared";
  user?: User;
  /** Shared mode: the team ids of the role mapping. */
  teams?: string[];
  /** Shared mode: the hiveD hives whose run tokens StewarD trusts. */
  hives?: string[];
}

/** Whose entries a view works on: the user's own, the org's or a team's. */
export type Space = { kind: "own" } | { kind: "org" } | { kind: "team"; team: string };
export const OWN: Space = { kind: "own" };

/** The team of a shared-mode team entry, from its owner (ADR-0023). */
export const teamOf = (e: Pick<Entry, "scope" | "owner_id">) =>
  e.scope === "team" && e.owner_id.startsWith("team:") ? e.owner_id.slice(5) : "";
/** The scope as the UI shows it: team entries name their team. */
export const scopeLabel = (e: Pick<Entry, "scope" | "owner_id">) => (teamOf(e) ? `team ${teamOf(e)}` : e.scope);

export const isOrgAdmin = (u?: User) => !!u?.roles.includes("org_admin");
export const isTeamAdmin = (u: User | undefined, team: string) => !!u?.roles.includes("team_admin:" + team);

export function isEditableScope(scope: string): boolean {
  return scope === "user" || scope.startsWith("workspace:") || scope.startsWith("agent:");
}

/** Entry content in a proposal (spec/proposals.md). */
export interface EntryDraft {
  scope: string;
  category: Category;
  key?: string;
  value: { text: string; data?: unknown };
  schema?: Entry["schema"];
  sensitivity: Sensitivity;
}

export type ProposalStatus = "pending" | "approved" | "rejected" | "superseded" | "stale" | "undone";

export interface Proposal {
  id: string;
  agent_id: string;
  key_id: string;
  kind: "create" | "update" | "delete";
  target_entry_id?: string;
  target_version?: number;
  draft?: EntryDraft;
  reason: string;
  status: ProposalStatus;
  created_at: string;
  decided_at?: string;
  result_entry_id?: string;
  result_version?: number;
  /** "user", or "rule:<rule id>" when an approval rule approved it; absent before M7. */
  decided_by?: string;
}

/** Approved by an approval rule and not undone: the user can undo it. */
export const undoable = (p: Proposal) => p.status === "approved" && !!p.decided_by?.startsWith("rule:");
export const byRule = (p: Proposal) => !!p.decided_by?.startsWith("rule:");

/** What an approval rule may cover (spec/proposals.md, Approval rules). */
export const RULE_KINDS = ["create", "update"] as const;
export const RULE_CATEGORIES: Category[] = ["style", "preference", "context", "expectation"];
export const RULE_SCOPES = ["agent", "workspace:*", "user"] as const;
export const RULE_DEFAULT_CAP = 10;
export const RULE_MAX_CAP = 50;

export interface RuleInput {
  agent_id: string;
  kinds: string[];
  categories: Category[];
  scopes: string[];
  daily_cap?: number;
  expires_at?: string | null;
}

export interface Rule {
  id: string;
  owner_id: string;
  agent_id: string;
  kinds: ("create" | "update")[];
  categories: Category[];
  scopes: string[];
  daily_cap: number;
  expires_at?: string | null;
  created_at: string;
  revoked_at?: string | null;
  active: boolean;
  /** Approvals by this rule in the last 24 hours, undone ones included. */
  approved_24h: number;
  last_used_at?: string | null;
}

export interface ProposalDetail {
  proposal: Proposal;
  /** The target as the agent saw it; null for create. */
  base: Entry | null;
  /** The target now; null for create. */
  current: Entry | null;
}

/** Built-in templates (spec/templates.md) and the categories they apply to. */
export const TEMPLATES = {
  checklist: { label: "Checklist", categories: ["expectation"] as Category[] },
  forbidden_actions: { label: "Forbidden actions", categories: ["boundary"] as Category[] },
  numeric_limit: { label: "Numeric limit", categories: ["expectation", "boundary"] as Category[] },
} as const;
export type TemplateName = keyof typeof TEMPLATES;

/** Categories that may be typed (spec/templates.md). */
export const TYPED_CATEGORIES: Category[] = ["expectation", "boundary"];

export const SOURCE_PREFIX = "agent_proposal:";

/** POST /v1/import (spec/export.md, Import). */
export interface ImportResult {
  from: string;
  entries: number;
  versions: number;
  skipped: { id: string; version: number; scope: string }[];
  ledgers: number;
  import_head?: { owner_id: string; seq: number; hash: string };
}

/** A chain kept read-only after an import, as GET /v1/ledger/imported shows it. */
export interface ImportedLedger {
  owner_id: string;
  imported_at: string;
  count: number;
  head: { seq: number; hash: string } | null;
  verify: VerifyResult;
}
