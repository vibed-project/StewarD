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
  value: { text: string };
  schema: null;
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
  value: { text: string };
  sensitivity: Sensitivity;
  version?: number;
}

export interface EntryRef {
  id: string;
  version: number;
}

export interface AccessEvent {
  id: string;
  seq: number;
  ts: string;
  agent_id: string;
  identity_verified: boolean;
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

export interface Agent {
  agent_id: string;
  clients: string[];
  reads: number;
  first_seen: string;
  last_seen: string;
  identity_verified: boolean;
}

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
