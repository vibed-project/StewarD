import { useCallback, useEffect, useState } from "react";
import { api, UNAUTHORIZED_EVENT } from "./api";
import { AgentsView } from "./AgentsView";
import { LedgerView } from "./LedgerView";
import { Login, takeLoginToken } from "./Login";
import { ProfileView } from "./ProfileView";
import { ProposalsView } from "./ProposalsView";

type Tab = "profile" | "proposals" | "agents" | "ledger";
type Auth = "checking" | "in" | "out" | "failed";

export function App() {
  const [auth, setAuth] = useState<Auth>("checking");
  const [tab, setTab] = useState<Tab>("profile");
  // Selecting "who read this" on an entry jumps to the ledger filtered by it.
  const [entryFilter, setEntryFilter] = useState<string>("");
  const [waiting, setWaiting] = useState(0);
  const [suggestions, setSuggestions] = useState(0);

  const refreshWaiting = useCallback(async () => {
    try {
      const [agents, reqs, props] = await Promise.all([api.agents(), api.requests("open"), api.proposals()]);
      setWaiting(agents.flatMap((a) => a.keys).filter((k) => k.status === "pending").length + reqs.length);
      setSuggestions(props.filter((p) => p.status === "pending" || p.status === "stale").length);
    } catch {
      // A 401 switches to the login screen through the event below.
    }
  }, []);

  useEffect(() => {
    const onUnauthorized = () => setAuth((a) => (a === "failed" ? a : "out"));
    window.addEventListener(UNAUTHORIZED_EVENT, onUnauthorized);
    void (async () => {
      const token = takeLoginToken();
      if (token) {
        try {
          await api.login(token);
        } catch {
          setAuth("failed");
          return;
        }
      }
      try {
        await api.agents();
        setAuth("in");
      } catch {
        setAuth((a) => (a === "checking" ? "out" : a));
      }
    })();
    return () => window.removeEventListener(UNAUTHORIZED_EVENT, onUnauthorized);
  }, []);

  useEffect(() => {
    if (auth === "in") void refreshWaiting();
  }, [auth, tab, refreshWaiting]);

  const header = (
    <header className="topbar">
      <div className="brand">
        <span className="logo" aria-hidden="true">◆</span> StewarD
        <span className="mode">local</span>
      </div>
      {auth === "in" && (
        <nav className="tabs" role="tablist">
          <button role="tab" aria-selected={tab === "profile"} className={tab === "profile" ? "active" : ""} onClick={() => setTab("profile")}>
            Profile
          </button>
          <button role="tab" aria-selected={tab === "proposals"} className={tab === "proposals" ? "active" : ""} onClick={() => setTab("proposals")}>
            Suggestions {suggestions > 0 && <span className="badge" aria-label={`${suggestions} waiting`}>{suggestions}</span>}
          </button>
          <button role="tab" aria-selected={tab === "agents"} className={tab === "agents" ? "active" : ""} onClick={() => setTab("agents")}>
            Agents {waiting > 0 && <span className="badge" aria-label={`${waiting} waiting`}>{waiting}</span>}
          </button>
          <button role="tab" aria-selected={tab === "ledger"} className={tab === "ledger" ? "active" : ""} onClick={() => setTab("ledger")}>
            Who read what
          </button>
          <button
            className="link"
            onClick={async () => {
              try {
                await api.logout();
              } finally {
                setAuth("out");
              }
            }}
          >
            Log out
          </button>
        </nav>
      )}
    </header>
  );

  if (auth === "checking") {
    return <div className="app">{header}</div>;
  }
  if (auth !== "in") {
    return (
      <div className="app">
        {header}
        <main>
          <Login failed={auth === "failed"} onLoggedIn={() => setAuth("in")} />
        </main>
      </div>
    );
  }
  return (
    <div className="app">
      {header}
      <main>
        {waiting > 0 && tab !== "agents" && (
          <div className="banner warn" role="status">
            {waiting === 1 ? "One decision is" : `${waiting} decisions are`} waiting for you.
            <button className="link" onClick={() => setTab("agents")}>
              Review
            </button>
          </div>
        )}
        {suggestions > 0 && tab !== "proposals" && (
          <div className="banner warn" role="status">
            {suggestions === 1 ? "An agent suggests" : `Agents suggest ${suggestions}`} {suggestions === 1 ? "a change" : "changes"} to your
            profile.
            <button className="link" onClick={() => setTab("proposals")}>
              Review
            </button>
          </div>
        )}
        {tab === "profile" && (
          <ProfileView
            onShowReads={(id) => {
              setEntryFilter(id);
              setTab("ledger");
            }}
          />
        )}
        {tab === "proposals" && <ProposalsView onChanged={() => void refreshWaiting()} />}
        {tab === "agents" && <AgentsView onChanged={() => void refreshWaiting()} />}
        {tab === "ledger" && <LedgerView entryFilter={entryFilter} onClearEntryFilter={() => setEntryFilter("")} />}
      </main>
    </div>
  );
}
