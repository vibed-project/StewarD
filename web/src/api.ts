import type { AccessEvent, Agent, Entry, EntryInput, VerifyResult } from "./types";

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
  ledger: (f: { agent?: string; entry?: string }) => {
    const q = new URLSearchParams();
    if (f.agent) q.set("agent", f.agent);
    if (f.entry) q.set("entry", f.entry);
    const qs = q.toString();
    return request<{ events: AccessEvent[] }>("GET", "/v1/ledger" + (qs ? "?" + qs : "")).then((r) => r.events);
  },
  verify: () => request<VerifyResult>("GET", "/v1/ledger/verify"),
  agents: () => request<{ agents: Agent[] }>("GET", "/v1/agents").then((r) => r.agents),
};

export function errorMessage(e: unknown): string {
  if (e instanceof ApiError) return e.message;
  if (e instanceof Error) return e.message;
  return String(e);
}
