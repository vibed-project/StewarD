import { useCallback, useEffect, useState } from "react";
import { api, serverMode, UNAUTHORIZED_EVENT } from "./api";
import { AgentsView } from "./AgentsView";
import { LedgerView } from "./LedgerView";
import { Login, SharedLogin, takeLoginToken } from "./Login";
import { ProfileView } from "./ProfileView";
import { ProposalsView } from "./ProposalsView";
import { SessionContext } from "./session";
import { isOrgAdmin, isTeamAdmin } from "./types";
import type { Me } from "./types";
import { UsersView } from "./UsersView";

type Tab = "profile" | "proposals" | "agents" | "ledger" | "org" | "team" | "users";
type Auth = "checking" | "in" | "out" | "failed";

export function App() {
  const [auth, setAuth] = useState<Auth>("checking");
  const [me, setMe] = useState<Me>({ mode: "local" });
  const [tab, setTab] = useState<Tab>("profile");
  // Selecting "who read this" on an entry jumps to the ledger filtered by it.
  const [entryFilter, setEntryFilter] = useState<string>("");
  const [waiting, setWaiting] = useState(0);
  const [suggestions, setSuggestions] = useState(0);
  // Org admins may read any team; others see their own.
  const [team, setTeam] = useState("");

  const refreshWaiting = useCallback(async () => {
    try {
      const [agents, reqs, props] = await Promise.all([api.agents(), api.requests("open"), api.proposals()]);
      setWaiting(agents.flatMap((a) => a.keys).filter((k) => k.status === "pending").length + reqs.length);
      setSuggestions(props.filter((p) => p.status === "pending" || p.status === "stale").length);
    } catch {
      // A 401 switches to the login screen through the event below.
    }
  }, []);

  const signedIn = useCallback(async () => {
    const m = await api.me();
    setMe(m);
    setTeam(m.user?.team_id ?? m.teams?.[0] ?? "");
    setAuth("in");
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
        await signedIn();
      } catch {
        setMe({ mode: serverMode ?? "local" });
        setAuth((a) => (a === "checking" ? "out" : a));
      }
    })();
    return () => window.removeEventListener(UNAUTHORIZED_EVENT, onUnauthorized);
  }, [signedIn]);

  useEffect(() => {
    if (auth === "in") void refreshWaiting();
  }, [auth, tab, refreshWaiting]);

  const shared = me.mode === "shared";
  const user = me.user;
  const teamChoices = isOrgAdmin(user) ? (me.teams ?? []) : user?.team_id ? [user.team_id] : [];
  const tabs: { id: Tab; label: string; badge?: number }[] = [
    { id: "profile", label: shared ? "My profile" : "Profile" },
    { id: "proposals", label: "Suggestions", badge: suggestions },
    { id: "agents", label: "Agents", badge: waiting },
    { id: "ledger", label: "Who read what" },
    ...(shared ? [{ id: "org" as Tab, label: "Organization" }] : []),
    ...(shared && teamChoices.length > 0 ? [{ id: "team" as Tab, label: "Team" }] : []),
    ...(shared && isOrgAdmin(user) ? [{ id: "users" as Tab, label: "Users" }] : []),
  ];

  const header = (
    <header className="topbar">
      <div className="brand">
        <span className="logo" aria-hidden="true">◆</span> StewarD
        <span className="mode">{shared ? "shared" : "local"}</span>
        {auth === "in" && user && <span className="who">{user.name}</span>}
      </div>
      {auth === "in" && (
        <nav className="tabs" role="tablist">
          {tabs.map((t) => (
            <button key={t.id} role="tab" aria-selected={tab === t.id} className={tab === t.id ? "active" : ""} onClick={() => setTab(t.id)}>
              {t.label}{" "}
              {!!t.badge && (
                <span className="badge" aria-label={`${t.badge} waiting`}>
                  {t.badge}
                </span>
              )}
            </button>
          ))}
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
            {shared ? "Sign out" : "Log out"}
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
        <main>{shared ? <SharedLogin /> : <Login failed={auth === "failed"} onLoggedIn={() => void signedIn()} />}</main>
      </div>
    );
  }
  return (
    <SessionContext.Provider value={me}>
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
              intro={
                shared
                  ? "Your own entries, plus what your org and team set for everyone (read-only here). Your entries override theirs for the same key, except boundaries, which always add up."
                  : undefined
              }
              onShowReads={(id) => {
                setEntryFilter(id);
                setTab("ledger");
              }}
            />
          )}
          {tab === "proposals" && <ProposalsView onChanged={() => void refreshWaiting()} />}
          {tab === "agents" && <AgentsView onChanged={() => void refreshWaiting()} />}
          {tab === "ledger" && <LedgerView entryFilter={entryFilter} onClearEntryFilter={() => setEntryFilter("")} />}
          {tab === "org" && (
            <ProfileView
              key="org"
              space={{ kind: "org" }}
              canWrite={isOrgAdmin(user)}
              intro={
                isOrgAdmin(user)
                  ? "Org entries reach every user's agents, subject to each user's grants. They cannot be restricted."
                  : "What your org sets for everyone's agents. Org admins edit these."
              }
            />
          )}
          {tab === "team" && team && (
            <>
              {teamChoices.length > 1 && (
                <div className="toolbar">
                  <label>
                    Team{" "}
                    <select value={team} onChange={(e) => setTeam(e.target.value)}>
                      {teamChoices.map((t) => (
                        <option key={t} value={t}>
                          {t}
                        </option>
                      ))}
                    </select>
                  </label>
                </div>
              )}
              <ProfileView
                key={"team:" + team}
                space={{ kind: "team", team }}
                canWrite={isTeamAdmin(user, team)}
                intro={
                  isTeamAdmin(user, team)
                    ? `Entries for everyone in team ${team}. They cannot be restricted.`
                    : `What team ${team} sets for its members' agents. Team admins edit these.`
                }
              />
            </>
          )}
          {tab === "users" && <UsersView />}
        </main>
      </div>
    </SessionContext.Provider>
  );
}
