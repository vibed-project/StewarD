import { useCallback, useEffect, useState } from "react";
import { api, errorMessage } from "./api";
import { EraseAccount } from "./EraseAccount";
import { ExportButton } from "./ExportButton";
import { ImportButton } from "./ImportButton";
import { formatTime, shortHash } from "./format";
import { readableSpaces, useSession } from "./session";
import { CATEGORY_LABEL, OWN, OWNER_AGENT, scopeLabel } from "./types";
import type { AccessEvent, Agent, Entry, ImportedLedger, VerifyResult } from "./types";

type Kind = "" | "read" | "check" | "export" | "forget" | "import";

export function LedgerView({ entryFilter, onClearEntryFilter }: { entryFilter: string; onClearEntryFilter: () => void }) {
  const [events, setEvents] = useState<AccessEvent[] | null>(null);
  const [agents, setAgents] = useState<Agent[]>([]);
  const [verify, setVerify] = useState<VerifyResult | null>(null);
  const [agentFilter, setAgentFilter] = useState("");
  const [kind, setKind] = useState<Kind>("");
  const [error, setError] = useState("");
  const [open, setOpen] = useState<string | null>(null);
  const [imported, setImported] = useState<ImportedLedger[]>([]);

  const load = useCallback(async () => {
    try {
      const [evs, ags, v, imp] = await Promise.all([
        api.ledger({ agent: agentFilter, entry: entryFilter, kind: kind || undefined }),
        api.agents(),
        api.verify(),
        api.importedLedgers(),
      ]);
      setImported(imp);
      setEvents([...evs].reverse()); // newest first
      setAgents(ags);
      setVerify(v);
      setError("");
    } catch (e) {
      setError(errorMessage(e));
    }
  }, [agentFilter, entryFilter, kind]);

  useEffect(() => {
    void load();
  }, [load]);

  return (
    <div className="ledger">
      <VerifyBanner result={verify} />
      {error && (
        <div className="banner error" role="alert">
          {error}
        </div>
      )}

      <section className="your-data">
        <div className="category-head">
          <h2>Your data</h2>
          <ExportButton space={OWN} label="Export all my data" />
        </div>
        <p className="muted small">
          One JSON file with every version of your entries, your agents, grants, requests and suggestions, and this ledger
          with its hashes. Restricted entries are in it in plain text, so keep it as carefully as the database. The export
          itself is recorded here. <code>stewardd ledger verify --file</code> checks the file without a server.
        </p>
        <p className="muted small">
          Import takes such a file into an empty profile, from this or another StewarD: entries with every version, and its
          ledgers, kept read-only. Keys, grants and suggestions are not imported.
        </p>
        <ImportButton onDone={() => void load()} />
        {imported.length > 0 && <ImportedLedgers ledgers={imported} />}
        <EraseAccount />
      </section>

      <section className="agents">
        <h2>Agents</h2>
        <p className="muted small">
          Every read is listed, including refused ones. Only reads with an approved client key count as verified; access is
          decided by the key and your grant, never by the name a client reports. Checks are agents testing their result
          against one of your typed expectations; only the outcome is recorded, never the result.
        </p>
        {agents.length === 0 ? (
          <p className="muted empty">No agent has read your profile yet.</p>
        ) : (
          <table className="agents-table">
            <thead>
              <tr>
                <th>Agent</th>
                <th>Clients</th>
                <th>Reads</th>
                <th>Refused</th>
                <th>Checks</th>
                <th>Last read</th>
                <th></th>
              </tr>
            </thead>
            <tbody>
              {agents.map((a) => (
                <tr key={a.agent_id} className={agentFilter === a.agent_id ? "selected" : ""}>
                  <td>
                    <strong>{a.agent_id}</strong> <span className={"chip status-" + a.status}>{a.status}</span>
                  </td>
                  <td className="small">{a.clients.join(", ") || "—"}</td>
                  <td>{a.reads}</td>
                  <td>{a.attempts}</td>
                  <td>{a.checks}</td>
                  <td className="small">{formatTime(a.last_seen)}</td>
                  <td>
                    <button className="link" onClick={() => setAgentFilter(agentFilter === a.agent_id ? "" : a.agent_id)}>
                      {agentFilter === a.agent_id ? "Show all" : "Only this agent"}
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>

      <section>
        <div className="category-head">
          <h2>Records</h2>
          <div className="form-row">
            <select
              aria-label="Record kind"
              value={kind}
              onChange={(e) => setKind(e.target.value as Kind)}
            >
              <option value="">All records</option>
              <option value="read">Reads only</option>
              <option value="check">Checks only</option>
              <option value="export">Your exports</option>
              <option value="forget">Entries you forgot</option>
              <option value="import">Your imports</option>
            </select>
            <button className="secondary" onClick={() => void load()}>
              Refresh
            </button>
          </div>
        </div>
        {(agentFilter || entryFilter) && (
          <div className="filters small">
            Filtered{agentFilter && <> by agent <span className="chip">{agentFilter}</span></>}
            {entryFilter && <> by entry <span className="chip">{entryFilter}</span></>}{" "}
            <button
              className="link"
              onClick={() => {
                setAgentFilter("");
                onClearEntryFilter();
              }}
            >
              clear
            </button>
          </div>
        )}
        {events === null ? (
          <p className="muted">Loading…</p>
        ) : events.length === 0 ? (
          <p className="muted empty">Nothing recorded{agentFilter || entryFilter || kind ? " for this filter" : ""}.</p>
        ) : (
          <ol className="timeline">
            {events.map((ev) => (
              <EventRow key={ev.id} ev={ev} open={open === ev.id} onToggle={() => setOpen(open === ev.id ? null : ev.id)} />
            ))}
          </ol>
        )}
      </section>
    </div>
  );
}

function VerifyBanner({ result }: { result: VerifyResult | null }) {
  if (!result) return null;
  if (!result.ok) {
    return (
      <div className="banner error" role="alert">
        <strong>Ledger integrity check failed</strong> at record #{result.broken_seq}: {result.reason}. Records from this
        point on may have been changed or removed outside StewarD.
      </div>
    );
  }
  return (
    <div className="banner ok">
      <strong>Ledger intact</strong> · {result.count} {result.count === 1 ? "record" : "records"} verified
      {result.head && (
        <>
          {" "}
          · head #{result.head.seq} <code title={result.head.hash}>{shortHash(result.head.hash)}</code>
          <span className="muted small"> Keep the head hash somewhere else to detect removal of the newest records later.</span>
        </>
      )}
    </div>
  );
}

/** Owner records name where the owner acted; agent records the client it reported. */
function clientLabel(ev: AccessEvent): string {
  if (ev.agent_id !== OWNER_AGENT) return ev.client;
  return ev.client === "cli" ? "the command line" : "the web UI or API";
}

function DecisionChip({ ev }: { ev: AccessEvent }) {
  if (ev.kind === "export" || ev.kind === "forget" || ev.kind === "import") return <span className="chip">{ev.kind}</span>;
  if (ev.kind === "check") {
    return (
      <span className={"chip outcome-" + ev.outcome}>
        check {ev.outcome}
        {ev.outcome === "fail" && ev.error_count ? ` · ${ev.error_count} ${ev.error_count === 1 ? "problem" : "problems"}` : ""}
      </span>
    );
  }
  if (!ev.decision) return <span className="chip" title="Recorded before client keys (M1)">delivered, unverified</span>;
  return <span className={"chip decision-" + ev.decision}>{ev.decision}</span>;
}

function EventRow({ ev, open, onToggle }: { ev: AccessEvent; open: boolean; onToggle: () => void }) {
  const [delivered, setDelivered] = useState<(Entry | { id: string; version: number; missing: true })[] | null>(null);
  const spaces = readableSpaces(useSession());
  const ownerEvent = ev.agent_id === OWNER_AGENT;

  useEffect(() => {
    if (!open || delivered) return;
    void Promise.all(
      ev.entries.map((r) =>
        api.entryVersion(r.id, r.version, spaces).catch(() => ({ id: r.id, version: r.version, missing: true as const })),
      ),
    ).then(setDelivered);
  }, [open, delivered, ev.entries]);

  return (
    <li className={"event" + (open ? " open" : "")}>
      <button className="event-head" onClick={onToggle} aria-expanded={open}>
        <span className="seq">#{ev.seq}</span>
        <span className="when small">{formatTime(ev.ts)}</span>
        <strong>{ownerEvent ? "You" : ev.agent_id}</strong>
        <DecisionChip ev={ev} />
        {ev.client && <span className="muted small">via {clientLabel(ev)}</span>}
        {!ev.kind && <span className="purpose">“{ev.purpose}”</span>}
        {!ownerEvent && (
          <span className="muted small">
            {ev.kind === "check" ? "1 expectation" : `${ev.entries.length} ${ev.entries.length === 1 ? "entry" : "entries"}`}
          </span>
        )}
      </button>
      {open && (
        <div className="event-body">
          <dl className="small">
            {!ownerEvent && (
              <>
                <dt>Identity</dt>
                <dd>{ev.identity_verified ? "verified (approved client key)" : "not verified"}</dd>
              </>
            )}
            {ev.key_id && (
              <>
                <dt>Client key</dt>
                <dd>
                  <code>{ev.key_id}</code>
                </dd>
              </>
            )}
            {ev.grant_id && (
              <>
                <dt>Grant</dt>
                <dd>
                  <code>{ev.grant_id}</code>
                </dd>
              </>
            )}
            {ev.workspace_id && (
              <>
                <dt>Workspace</dt>
                <dd>{ev.workspace_id}</dd>
              </>
            )}
            {!ownerEvent && (
              <>
                <dt>Session</dt>
                <dd>
                  <code>{ev.session_id || "—"}</code>
                </dd>
              </>
            )}
            <dt>Record hash</dt>
            <dd>
              <code title={ev.hash}>{shortHash(ev.hash)}</code>
            </dd>
          </dl>
          {ownerEvent ? (
            <p className="muted small">
              {ev.kind === "forget"
                ? `You forgot entry ${ev.entries[0]?.id ?? ""} (${ev.entries[0]?.version ?? 0} ${ev.entries[0]?.version === 1 ? "version" : "versions"}) for good. Records that delivered it no longer show its text.`
                : ev.kind === "import"
                  ? ev.import_head
                    ? `You imported an export of ${ev.import_head.owner_id}. Its ledger ends at record #${ev.import_head.seq}, hash ${shortHash(ev.import_head.hash)}; it is kept read-only under Your data.`
                    : "You imported an export whose ledger was empty."
                  : "You exported all your data. Nothing was delivered to an agent."}
            </p>
          ) : (
            <h3>{ev.kind === "check" ? "Checked against" : "Delivered"}</h3>
          )}
          {ev.kind === "check" && (
            <p className="muted small">
              The agent's result {ev.outcome === "pass" ? "met" : "did not meet"} this expectation
              {ev.outcome === "fail" ? ` (${ev.error_count} ${ev.error_count === 1 ? "problem" : "problems"})` : ""}. The result
              itself is not stored.
            </p>
          )}
          {ownerEvent ? null : ev.entries.length === 0 ? (
            <p className="muted small">
              Nothing was delivered
              {ev.decision === "pending"
                ? ": the client was waiting for approval"
                : ev.withheld?.length
                  ? ": your organization's policy withheld it"
                  : ev.decision === "denied"
                    ? ": access was refused"
                    : ""}
              .
            </p>
          ) : delivered === null ? (
            <p className="muted small">Loading…</p>
          ) : (
            <ul className="delivered">
              {delivered.map((d) =>
                "missing" in d ? (
                  <li key={d.id + d.version} className="muted small">
                    {d.id} v{d.version}: text no longer stored (forgotten, or not readable for you)
                  </li>
                ) : (
                  <li key={d.id + d.version}>
                    <span className="chip">{CATEGORY_LABEL[d.category]}</span> <span className="chip scope">{scopeLabel(d)}</span>{" "}
                    {d.value.text} <span className="muted small">v{d.version}</span>
                  </li>
                ),
              )}
            </ul>
          )}
          {ev.withheld?.length ? (
            <>
              <h3>Withheld by your organization's policy</h3>
              <ul className="delivered">
                {ev.withheld.map((w) => (
                  <li key={w.category + w.scope}>
                    <span className="chip">{CATEGORY_LABEL[w.category]}</span> <span className="chip scope">{w.scope}</span>{" "}
                    {w.entries.length} {w.entries.length === 1 ? "entry" : "entries"}: {w.reason}
                  </li>
                ))}
              </ul>
            </>
          ) : null}
        </div>
      )}
    </li>
  );
}

/** Chains brought in by imports, read-only, with their own verification. */
function ImportedLedgers({ ledgers }: { ledgers: ImportedLedger[] }) {
  return (
    <>
      <h3>Imported ledgers</h3>
      <table className="agents-table">
        <thead>
          <tr>
            <th>From</th>
            <th>Imported</th>
            <th>Records</th>
            <th>Head</th>
            <th>Check</th>
          </tr>
        </thead>
        <tbody>
          {ledgers.map((l, i) => (
            <tr key={i}>
              <td>
                <code>{l.owner_id}</code>
              </td>
              <td>{formatTime(l.imported_at)}</td>
              <td>{l.count}</td>
              <td>{l.head ? <code title={l.head.hash}>#{l.head.seq} {shortHash(l.head.hash)}</code> : "empty"}</td>
              <td>{l.verify.ok ? "intact" : <span className="error">broken at #{l.verify.broken_seq}</span>}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </>
  );
}
