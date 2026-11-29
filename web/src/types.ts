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
  /** Absent on M1 records, which were all deliveries. */
  decision?: Decision;
  key_id?: string;
  client: string;
  session_id: string;
  workspace_id: string;
  purpose: string;
  entries: EntryRef[];
  grant_id: string | null;
  prev_hash: string;
  hash: string;
}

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
  origin: "stdio" | "issued";
  client: string;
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
export function isEditableScope(scope: string): boolean {
  return scope === "user" || scope.startsWith("workspace:") || scope.startsWith("agent:");
}
