import { useCallback, useEffect, useState } from "react";
import { api, errorMessage } from "./api";
import { useSession } from "./session";
import { formatFingerprint, formatTime } from "./format";
import { GrantEditor, GrantSummary } from "./GrantEditor";
import { RuleEditor, RuleSummary } from "./RuleEditor";
import { CATEGORY_LABEL } from "./types";
import type { AccessRequest, Agent, ClientKey, GrantInput, Rule } from "./types";

type Editing =
  | { kind: "approve"; key: ClientKey }
  | { kind: "grant"; agent: Agent }
  | { kind: "rule"; agent: Agent }
  | null;

const STATUS_LABEL: Record<Agent["status"], string> = {
  approved: "approved",
  pending: "waiting for you",
  revoked: "revoked",
  unknown: "no key",
};

export function AgentsView({ onChanged }: { onChanged: () => void }) {
  const shared = useSession().mode === "shared";
  const [agents, setAgents] = useState<Agent[] | null>(null);
  const [requests, setRequests] = useState<AccessRequest[]>([]);
  const [rules, setRules] = useState<Rule[]>([]);
  const [error, setError] = useState("");
  const [editing, setEditing] = useState<Editing>(null);
  const [confirmRevoke, setConfirmRevoke] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      const [as, rs, rl] = await Promise.all([api.agents(), api.requests("open"), api.rules()]);
      setAgents(as);
      setRequests(rs);
      setRules(rl);
      setError("");
    } catch (e) {
      setError(errorMessage(e));
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const act = async (f: () => Promise<unknown>) => {
    try {
      await f();
      setEditing(null);
      setConfirmRevoke(null);
      await load();
      onChanged();
    } catch (e) {
      setError(errorMessage(e));
    }
  };

  if (agents === null && !error) return <p className="muted">Loading…</p>;
  const pendingKeys = (agents ?? []).flatMap((a) => a.keys.filter((k) => k.status === "pending"));
  const known = (agents ?? []).filter((a) => a.keys.length > 0);
  const ledgerOnly = (agents ?? []).filter((a) => a.keys.length === 0);

  return (
    <div className="agents-view">
      {error && (
        <div className="banner error" role="alert">
          {error}
          <button className="link" onClick={() => setError("")}>
            dismiss
          </button>
        </div>
      )}

      <section className="attention">
        <div className="category-head">
          <h2>Waiting for your approval</h2>
          <button className="secondary" onClick={() => void load()}>
            Refresh
          </button>
        </div>
        {pendingKeys.length === 0 && requests.length === 0 && (
          <p className="muted empty">
            {shared
              ? "Nothing is waiting. Agents ask here when they want more of your profile than their grant allows."
              : "Nothing is waiting. New clients appear here the first time they connect."}
          </p>
        )}
        <ul className="entries">
          {pendingKeys.map((k) =>
            editing?.kind === "approve" && editing.key.id === k.id ? (
              <li key={k.id} className="entry">
                <div className="fingerprint-row">
                  <strong>Approve {k.agent_id}</strong> key <code className="fingerprint">{formatFingerprint(k.fingerprint)}</code>
                </div>
                <GrantEditor
                  agentId={k.agent_id}
                  saveLabel="Approve and grant"
                  onSave={(g: GrantInput) => act(() => api.approveKey(k.id, g))}
                  onCancel={() => setEditing(null)}
                />
              </li>
            ) : (
              <li key={k.id} className="entry">
                <div>
                  New client <strong>{k.agent_id}</strong>
                  {k.client && <span className="muted small"> via {k.client}</span>}{" "}
                  <span className="muted small">first seen {formatTime(k.created_at)}</span>
                </div>
                <div className="fingerprint-row">
                  Key fingerprint <code className="fingerprint">{formatFingerprint(k.fingerprint)}</code>
                </div>
                <p className="muted small">
                  Approve only if your agent shows this same fingerprint (it prints it when it starts and in its
                  StewarD answer). Until then it receives nothing.
                </p>
                <div className="entry-actions">
                  <button onClick={() => setEditing({ kind: "approve", key: k })}>Review and approve</button>
                  <button className="link danger" onClick={() => void act(() => api.revokeKey(k.id))}>
                    Reject this key
                  </button>
                </div>
              </li>
            ),
          )}
          {requests.map((r) => {
            const waitingKey = pendingKeys.find((k) => k.id === r.key_id);
            return (
            <li key={r.id} className="entry">
              <div>
                <strong>{r.agent_id}</strong> asks to read{" "}
                {r.categories.map((c) => (
                  <span key={c} className="chip">
                    {CATEGORY_LABEL[c]}
                  </span>
                ))}
              </div>
              <div className="purpose">“{r.reason}”</div>
              {waitingKey && (
                <p className="muted small">
                  This client is not approved yet: allowing also approves its key{" "}
                  <code>{formatFingerprint(waitingKey.fingerprint)}</code>. Compare it first.
                </p>
              )}
              <div className="entry-actions">
                <button onClick={() => void act(() => api.approveRequest(r.id))}>Allow</button>
                <button className="secondary" onClick={() => void act(() => api.rejectRequest(r.id))}>
                  Decline
                </button>
                <span className="muted small">{formatTime(r.created_at)}</span>
              </div>
            </li>
            );
          })}
        </ul>
      </section>

      <section>
        <h2>Agents</h2>
        {known.length === 0 && <p className="muted empty">No agent has a key yet.</p>}
        <ul className="entries">
          {known.map((a) => {
            // The agent's unrevoked rule, which may have expired (newest first).
            const rule = rules.find((r) => r.agent_id === a.agent_id && !r.revoked_at);
            return (
            <li key={a.agent_id} className="entry agent">
              <div className="agent-head">
                <strong>{a.agent_id}</strong> <span className={"chip status-" + a.status}>{STATUS_LABEL[a.status]}</span>
                <span className="muted small">
                  {a.reads} {a.reads === 1 ? "read" : "reads"}
                  {a.attempts > 0 && <>, {a.attempts} refused</>}
                  {a.checks > 0 && <>, {a.checks} {a.checks === 1 ? "check" : "checks"}</>}
                  {a.pending_proposals > 0 && <>, {a.pending_proposals} {a.pending_proposals === 1 ? "suggestion" : "suggestions"} waiting</>}
                  {a.clients.length > 0 && <> · {a.clients.join(", ")}</>}
                </span>
              </div>
              <div className="small">
                {a.active_grant ? (
                  <>
                    <span className="muted">Grant:</span> <GrantSummary g={a.active_grant} />
                  </>
                ) : (
                  <span className="muted">No active grant: receives nothing.</span>
                )}
              </div>
              {a.status === "approved" && (
                <div className="small">
                  {rule ? (
                    <>
                      <span className="muted">Approved without asking:</span> <RuleSummary r={rule} />
                      {!rule.active && <span className="chip status-revoked">expired</span>}
                    </>
                  ) : (
                    <span className="muted">No approval rule: every suggestion waits for you.</span>
                  )}
                </div>
              )}
              {a.status === "pending" && (
                <p className="muted small">Approve its key above before granting access.</p>
              )}
              {editing?.kind === "rule" && editing.agent.agent_id === a.agent_id ? (
                <RuleEditor
                  agentId={a.agent_id}
                  initial={rule}
                  onSave={(r) => act(() => api.createRule(r))}
                  onCancel={() => setEditing(null)}
                />
              ) : editing?.kind === "grant" && editing.agent.agent_id === a.agent_id ? (
                <GrantEditor
                  agentId={a.agent_id}
                  initial={a.active_grant}
                  saveLabel="Save grant"
                  onSave={(g) => act(() => api.createGrant(a.agent_id, g))}
                  onCancel={() => setEditing(null)}
                />
              ) : (
                a.status === "approved" && (
                  <div className="entry-actions">
                    <button className="link" onClick={() => setEditing({ kind: "grant", agent: a })}>
                      {a.active_grant ? "Change grant" : "Grant access"}
                    </button>
                    {a.active_grant && (
                      <button className="link danger" onClick={() => void act(() => api.revokeGrant(a.active_grant!.id))}>
                        Revoke grant
                      </button>
                    )}
                    <button className="link" onClick={() => setEditing({ kind: "rule", agent: a })}>
                      {rule ? "Change approval rule" : "Approve suggestions without asking…"}
                    </button>
                    {rule && (
                      <button className="link danger" onClick={() => void act(() => api.revokeRule(rule.id))}>
                        Revoke rule
                      </button>
                    )}
                    {confirmRevoke === a.agent_id ? (
                      <>
                        <span className="small">
                          Revoke all keys, the grant{rule ? " and the approval rule" : ""} of {a.agent_id}?
                        </span>
                        <button className="link danger" onClick={() => void act(() => api.revokeAgent(a.agent_id))}>
                          Revoke agent
                        </button>
                        <button className="link" onClick={() => setConfirmRevoke(null)}>
                          Keep
                        </button>
                      </>
                    ) : (
                      <button className="link danger" onClick={() => setConfirmRevoke(a.agent_id)}>
                        Revoke agent…
                      </button>
                    )}
                  </div>
                )
              )}
              <details className="keys">
                <summary className="small muted">
                  {a.keys.length} {a.keys.length === 1 ? "key" : "keys"}
                </summary>
                <table className="agents-table">
                  <tbody>
                    {a.keys.map((k) => (
                      <tr key={k.id}>
                        <td>
                          <code>{formatFingerprint(k.fingerprint)}</code>
                        </td>
                        <td>
                          <span className={"chip status-" + k.status}>{k.status}</span>
                        </td>
                        <td className="small">{keyOrigin(k)}</td>
                        <td className="small">{k.last_used_at ? "used " + formatTime(k.last_used_at) : "never used"}</td>
                        <td>
                          {k.status !== "revoked" && (
                            <button className="link danger" onClick={() => void act(() => api.revokeKey(k.id))}>
                              revoke
                            </button>
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </details>
            </li>
            );
          })}
        </ul>
        {ledgerOnly.length > 0 && (
          <p className="muted small">
            Also seen in the ledger without a key: {ledgerOnly.map((a) => a.agent_id).join(", ")}. These reads were refused
            or predate client keys.
          </p>
        )}
      </section>

      <IssueKey onIssued={() => void load()} />
      <BindHived onBound={() => void load()} />
    </div>
  );
}

/** Creates an approved key for a client that connects over HTTP. */
function keyOrigin(k: ClientKey): string {
  switch (k.origin) {
    case "issued":
      return "issued by you";
    case "hived":
      return k.hived ? `hiveD ${k.hived.hive}/${k.hived.colony}/${k.hived.agent}` : "hiveD";
    default:
      return "created on first connect";
  }
}

const ID = /^[A-Za-z0-9_.:-]{1,128}$/;

/** Binds a hiveD agent's run tokens to this user (ADR-0015); shown only
 * when the server trusts a hive. */
function BindHived({ onBound }: { onBound: () => void }) {
  const hives = useSession().hives ?? [];
  const [hive, setHive] = useState("");
  const [colony, setColony] = useState("");
  const [agent, setAgent] = useState("");
  const [agentId, setAgentId] = useState("");
  const [error, setError] = useState("");
  const [bound, setBound] = useState("");
  if (hives.length === 0) return null;
  const h = hive || hives[0] || "";
  const valid = [colony, agent, agentId].every((v) => ID.test(v.trim()));

  return (
    <section>
      <h2>Bind a hiveD agent</h2>
      <p className="muted small">
        A hiveD agent needs no key: its Keeper signs a run token for each Run, and StewarD checks it. Bind the agent to
        you, and its Runs read your profile under the agent id you choose; each read lands in your ledger with the Run.
        Others can bind the same agent for themselves: a Run reads the profile of the person hiveD says it acts for. Once
        two people have bound it, Runs that name no one get nothing.
      </p>
      <form
        className="form-row"
        onSubmit={async (e) => {
          e.preventDefault();
          if (!valid) return;
          try {
            const k = await api.bindHived(agentId.trim(), h, colony.trim(), agent.trim());
            setBound(`${h}/${colony.trim()}/${agent.trim()} is bound to ${k.agent_id}.`);
            setColony("");
            setAgent("");
            setAgentId("");
            setError("");
            onBound();
          } catch (err) {
            setBound("");
            setError(errorMessage(err));
          }
        }}
      >
        {hives.length > 1 ? (
          <select value={h} onChange={(e) => setHive(e.target.value)} aria-label="hive">
            {hives.map((x) => (
              <option key={x}>{x}</option>
            ))}
          </select>
        ) : (
          <span className="small">
            hive <code>{h}</code>
          </span>
        )}
        <input placeholder="colony" value={colony} onChange={(e) => setColony(e.target.value)} aria-label="colony" />
        <input placeholder="hiveD agent" value={agent} onChange={(e) => setAgent(e.target.value)} aria-label="hiveD agent" />
        <input placeholder="agent id here" value={agentId} onChange={(e) => setAgentId(e.target.value)} aria-label="agent id" />
        <button type="submit" disabled={!valid}>
          Bind
        </button>
        {error && <span className="small error-text">{error}</span>}
        {bound && <span className="small">{bound}</span>}
      </form>
    </section>
  );
}

function IssueKey({ onIssued }: { onIssued: () => void }) {
  const shared = useSession().mode === "shared";
  const [agentId, setAgentId] = useState("");
  const [issued, setIssued] = useState<{ agent: string; key: string } | null>(null);
  const [error, setError] = useState("");
  const valid = /^[A-Za-z0-9_.:-]{1,128}$/.test(agentId.trim());

  return (
    <section>
      <h2>{shared ? "Connect an agent" : "Connect a client over HTTP"}</h2>
      {shared ? (
        <p className="muted small">
          Create a key for each agent you use. Agents connect to <code>{location.origin}/mcp</code> with it, or through{" "}
          <code>stewardd mcp --remote</code> if they only speak stdio. The key is approved with the default grant; it reads
          your profile and your org's and team's entries, and every read lands in your ledger.
        </p>
      ) : (
        <p className="muted small">
          Clients you start with <code>stewardd mcp</code> create their own key and show up above. A client that connects to{" "}
          <code>{location.origin}/mcp</code> needs a key from you instead; it is approved with the default grant.
        </p>
      )}
      {issued ? (
        <div className="issued">
          <p>
            Key for <strong>{issued.agent}</strong>. Copy it now: StewarD keeps only a hash and cannot show it again.
          </p>
          <code className="secret">{issued.key}</code>
          <p className="small muted">
            Send it as <code>Authorization: Bearer {issued.key.slice(0, 9)}…</code> with every request to /mcp.
          </p>
          {shared && (
            <p className="small muted">
              For a stdio client, save it in a file only you can read and run{" "}
              <code>
                stewardd mcp --remote {location.origin} --key-file ~/.config/steward/keys/{issued.agent}.key
              </code>
              .
            </p>
          )}
          <div className="form-actions">
            <button className="secondary" onClick={() => void navigator.clipboard?.writeText(issued.key)}>
              Copy
            </button>
            <button className="secondary" onClick={() => setIssued(null)}>
              Done
            </button>
          </div>
        </div>
      ) : (
        <form
          className="form-row"
          onSubmit={async (e) => {
            e.preventDefault();
            if (!valid) return;
            try {
              const r = await api.issueKey(agentId.trim());
              setIssued({ agent: r.client_key.agent_id, key: r.key });
              setAgentId("");
              setError("");
              onIssued();
            } catch (err) {
              setError(errorMessage(err));
            }
          }}
        >
          <input placeholder="agent id, e.g. cursor" value={agentId} onChange={(e) => setAgentId(e.target.value)} aria-label="agent id" />
          <button type="submit" disabled={!valid}>
            Create key
          </button>
          {error && <span className="small error-text">{error}</span>}
        </form>
      )}
    </section>
  );
}
