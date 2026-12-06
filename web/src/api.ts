import type {
  AccessEvent,
  AccessRequest,
  Agent,
  ClientKey,
  Entry,
  EntryInput,
  Grant,
  GrantInput,
  Proposal,
  ProposalDetail,
  ProposalStatus,
  VerifyResult,
} from "./types";

/** Fired on any 401 so the app can show the login screen. */
export const UNAUTHORIZED_EVENT = "steward:unauthorized";

export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
  ) {
    super(message);
  }
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(path, {
    method,
    headers: body === undefined ? {} : { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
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

export const api = {
  listEntries: () => request<{ entries: Entry[] }>("GET", "/v1/entries").then((r) => r.entries),
  createEntry: (in_: EntryInput) => request<Entry>("POST", "/v1/entries", in_),
  updateEntry: (id: string, in_: EntryInput) => request<Entry>("PUT", `/v1/entries/${encodeURIComponent(id)}`, in_),
  deleteEntry: (id: string, version: number) =>
    request<Entry>("DELETE", `/v1/entries/${encodeURIComponent(id)}?version=${version}`),
  entryVersion: (id: string, version: number) =>
    request<Entry>("GET", `/v1/entries/${encodeURIComponent(id)}/versions/${version}`),
  ledger: (f: { agent?: string; entry?: string; kind?: "read" | "check" }) => {
    const q = new URLSearchParams();
    if (f.agent) q.set("agent", f.agent);
    if (f.entry) q.set("entry", f.entry);
    if (f.kind) q.set("kind", f.kind);
    const qs = q.toString();
    return request<{ events: AccessEvent[] }>("GET", "/v1/ledger" + (qs ? "?" + qs : "")).then((r) => r.events);
  },
  verify: () => request<VerifyResult>("GET", "/v1/ledger/verify"),
  agents: () => request<{ agents: Agent[] }>("GET", "/v1/agents").then((r) => r.agents),

  login: (token: string) => request<void>("POST", "/v1/session", { token }),
  logout: () => request<void>("DELETE", "/v1/session"),

  issueKey: (agentId: string) =>
    request<{ key: string; client_key: ClientKey }>("POST", "/v1/agents", { agent_id: agentId }),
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
};

export function errorMessage(e: unknown): string {
  if (e instanceof ApiError) return e.message;
  if (e instanceof Error) return e.message;
  return String(e);
}
