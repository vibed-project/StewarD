import type {
  AccessEvent,
  AccessRequest,
  Agent,
  ClientKey,
  Entry,
  EntryInput,
  Grant,
  GrantInput,
  ImportedLedger,
  ImportResult,
  Proposal,
  ProposalDetail,
  ProposalStatus,
  Rule,
  RuleInput,
  Space,
  Me,
  User,
  VerifyResult,
} from "./types";
import { OWN } from "./types";

/** Fired on any 401 so the app can show the login screen. */
export const UNAUTHORIZED_EVENT = "steward:unauthorized";

/** The server mode from the last response's X-Steward-Mode header. */
export let serverMode: "local" | "shared" | null = null;

const enc = encodeURIComponent;

function entriesBase(s: Space): string {
  switch (s.kind) {
    case "own":
      return "/v1/entries";
    case "org":
      return "/v1/org/entries";
    case "team":
      return `/v1/teams/${enc(s.team)}/entries`;
  }
}

export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
  ) {
    super(message);
  }
}

async function request<T>(method: string, path: string, body?: unknown, rawBody?: string): Promise<T> {
  const sent = rawBody ?? (body === undefined ? undefined : JSON.stringify(body));
  const res = await fetch(path, {
    method,
    headers: sent === undefined ? {} : { "Content-Type": "application/json" },
    body: sent,
  });
  const mode = res.headers.get("X-Steward-Mode");
  if (mode === "local" || mode === "shared") serverMode = mode;
  // Branch on the status code and the JSON error code only; statusText is
  // empty over HTTP/2.
  const text = await res.text();
  let data: unknown = undefined;
  try {
    data = text ? JSON.parse(text) : undefined;
  } catch {
    // Non-JSON bodies (for example the cross-origin guard's 403) fall through.
  }
  if (res.status === 401 && path !== "/v1/session") {
    window.dispatchEvent(new Event(UNAUTHORIZED_EVENT));
  }
  if (!res.ok) {
    const err = (data as { error?: { code?: string; message?: string } } | undefined)?.error;
    throw new ApiError(res.status, err?.code ?? "http_" + res.status, err?.message ?? (text || "request failed"));
  }
  return data as T;
}

function exportPath(s: Space): string {
  switch (s.kind) {
    case "own":
      return "/v1/export";
    case "org":
      return "/v1/org/export";
    case "team":
      return `/v1/teams/${enc(s.team)}/export`;
  }
}

/**
 * Exports a space (spec/export.md) and returns the file as the server
 * wrote it, so its hashes still verify.
 */
async function exportFile(s: Space): Promise<{ blob: Blob; filename: string }> {
  const res = await fetch(exportPath(s), { method: "POST" });
  if (res.status === 401) window.dispatchEvent(new Event(UNAUTHORIZED_EVENT));
  if (!res.ok) {
    const text = await res.text();
    let err: { code?: string; message?: string } | undefined;
    try {
      err = (JSON.parse(text) as { error?: { code?: string; message?: string } }).error;
    } catch {
      // Non-JSON bodies fall through.
    }
    throw new ApiError(res.status, err?.code ?? "http_" + res.status, err?.message ?? (text || "export failed"));
  }
  const m = /filename="([^"]+)"/.exec(res.headers.get("Content-Disposition") ?? "");
  return { blob: await res.blob(), filename: m?.[1] ?? "steward-export.json" };
}

export const api = {
  me: () => request<Me>("GET", "/v1/me"),
  listEntries: (s: Space = OWN) => request<{ entries: Entry[] }>("GET", entriesBase(s)).then((r) => r.entries),
  createEntry: (in_: EntryInput, s: Space = OWN) => request<Entry>("POST", entriesBase(s), in_),
  updateEntry: (id: string, in_: EntryInput, s: Space = OWN) => request<Entry>("PUT", `${entriesBase(s)}/${enc(id)}`, in_),
  deleteEntry: (id: string, version: number, s: Space = OWN) =>
    request<Entry>("DELETE", `${entriesBase(s)}/${enc(id)}?version=${version}`),
  /** Removes the entry and every version for good (spec/export.md, Forget). */
  forgetEntry: (id: string, version: number, s: Space = OWN) =>
    request<{ forgotten: { id: string; version: number }; scrubbed: boolean }>(
      "DELETE",
      `${entriesBase(s)}/${enc(id)}?version=${version}&forget=true`,
    ),
  /** The entry at a version, looked up in each space in turn (a read may deliver org and team entries). */
  entryVersion: async (id: string, version: number, spaces: Space[] = [OWN]): Promise<Entry> => {
    let last: unknown = new Error("not found");
    for (const s of spaces) {
      try {
        return await request<Entry>("GET", `${entriesBase(s)}/${enc(id)}/versions/${version}`);
      } catch (e) {
        last = e;
        if (!(e instanceof ApiError && e.status === 404)) break;
      }
    }
    throw last;
  },
  users: () => request<{ users: User[] }>("GET", "/v1/users").then((r) => r.users),
  setUserDisabled: (ownerId: string, disabled: boolean) =>
    request<User>("POST", `/v1/users/${enc(ownerId)}/${disabled ? "disable" : "enable"}`),
  ledger: (f: { agent?: string; entry?: string; kind?: "read" | "check" | "export" | "forget" | "import" }) => {
    const q = new URLSearchParams();
    if (f.agent) q.set("agent", f.agent);
    if (f.entry) q.set("entry", f.entry);
    if (f.kind) q.set("kind", f.kind);
    const qs = q.toString();
    return request<{ events: AccessEvent[] }>("GET", "/v1/ledger" + (qs ? "?" + qs : "")).then((r) => r.events);
  },
  verify: () => request<VerifyResult>("GET", "/v1/ledger/verify"),
  exportFile,
  agents: () => request<{ agents: Agent[] }>("GET", "/v1/agents").then((r) => r.agents),

  login: (token: string) => request<void>("POST", "/v1/session", { token }),
  logout: () => request<void>("DELETE", "/v1/session"),
  /** Imports an export file into the empty own profile; the file is sent as it is, so its hashes still verify. */
  importFile: (text: string, s: Space = OWN) =>
    request<ImportResult>("POST", exportPath(s).replace(/export$/, "import"), undefined, text),
  importedLedgers: () => request<{ ledgers: ImportedLedger[] }>("GET", "/v1/ledger/imported").then((r) => r.ledgers),
  /** Shared mode: erases the signed-in user's account (spec/export.md, Erase). */
  eraseMe: (ownerId: string) => request<void>("POST", "/v1/me/erase", { confirm: ownerId }),
  /** Org admins: erases a disabled user's account. */
  eraseUser: (ownerId: string) => request<void>("POST", `/v1/users/${enc(ownerId)}/erase`, { confirm: ownerId }),

  issueKey: (agentId: string) =>
    request<{ key: string; client_key: ClientKey }>("POST", "/v1/agents", { agent_id: agentId }),
  bindHived: (agentId: string, hive: string, colony: string, agent: string) =>
    request<ClientKey>("POST", "/v1/agents/hived", { agent_id: agentId, hive, colony, agent }),
  revokeAgent: (agentId: string) => request<Agent>("POST", `/v1/agents/${encodeURIComponent(agentId)}/revoke`),
  approveKey: (id: string, grant?: GrantInput) =>
    request<{ client_key: ClientKey; grant: Grant }>(
      "POST",
      `/v1/keys/${encodeURIComponent(id)}/approve`,
      grant === undefined ? undefined : { grant },
    ),
  revokeKey: (id: string) => request<ClientKey>("POST", `/v1/keys/${encodeURIComponent(id)}/revoke`),
  createGrant: (agentId: string, g: GrantInput) => request<Grant>("POST", "/v1/grants", { agent_id: agentId, ...g }),
  revokeGrant: (id: string) => request<Grant>("POST", `/v1/grants/${encodeURIComponent(id)}/revoke`),
  requests: (status?: AccessRequest["status"]) =>
    request<{ requests: AccessRequest[] }>("GET", "/v1/requests" + (status ? "?status=" + status : "")).then(
      (r) => r.requests,
    ),
  approveRequest: (id: string) =>
    request<{ request: AccessRequest; grant: Grant }>("POST", `/v1/requests/${encodeURIComponent(id)}/approve`),
  rejectRequest: (id: string) => request<AccessRequest>("POST", `/v1/requests/${encodeURIComponent(id)}/reject`),

  proposals: (status?: ProposalStatus) =>
    request<{ proposals: Proposal[] }>("GET", "/v1/proposals" + (status ? "?status=" + status : "")).then(
      (r) => r.proposals,
    ),
  proposal: (id: string) => request<ProposalDetail>("GET", `/v1/proposals/${encodeURIComponent(id)}`),
  approveProposal: (id: string, opts: { draft?: EntryInput; rebase?: boolean } = {}) =>
    request<{ proposal: Proposal; entry: Entry }>(
      "POST",
      `/v1/proposals/${encodeURIComponent(id)}/approve`,
      opts.draft || opts.rebase ? opts : undefined,
    ),
  rejectProposal: (id: string) => request<Proposal>("POST", `/v1/proposals/${encodeURIComponent(id)}/reject`),
  /** Undoes a change an approval rule made (spec/proposals.md, Undo). */
  undoProposal: (id: string) =>
    request<{ proposal: Proposal; entry: Entry }>("POST", `/v1/proposals/${encodeURIComponent(id)}/undo`),

  rules: (agentId?: string) =>
    request<{ rules: Rule[] }>("GET", "/v1/rules" + (agentId ? "?agent=" + encodeURIComponent(agentId) : "")).then((r) => r.rules),
  createRule: (r: RuleInput) => request<Rule>("POST", "/v1/rules", r),
  revokeRule: (id: string) => request<Rule>("DELETE", `/v1/rules/${encodeURIComponent(id)}`),
};

export function errorMessage(e: unknown): string {
  if (e instanceof ApiError) return e.message;
  if (e instanceof Error) return e.message;
  return String(e);
}
