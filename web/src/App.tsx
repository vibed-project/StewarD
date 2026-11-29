import { useState } from "react";
import { ProfileView } from "./ProfileView";
import { LedgerView } from "./LedgerView";

type Tab = "profile" | "ledger";

export function App() {
  const [tab, setTab] = useState<Tab>("profile");
  // Selecting "who read this" on an entry jumps to the ledger filtered by it.
  const [entryFilter, setEntryFilter] = useState<string>("");

  return (
    <div className="app">
      <header className="topbar">
        <div className="brand">
          <span className="logo" aria-hidden="true">◆</span> StewarD
          <span className="mode">local</span>
        </div>
        <nav className="tabs" role="tablist">
          <button role="tab" aria-selected={tab === "profile"} className={tab === "profile" ? "active" : ""} onClick={() => setTab("profile")}>
            Profile
          </button>
          <button role="tab" aria-selected={tab === "ledger"} className={tab === "ledger" ? "active" : ""} onClick={() => setTab("ledger")}>
            Who read what
          </button>
        </nav>
      </header>
      <main>
        {tab === "profile" ? (
          <ProfileView
            onShowReads={(id) => {
              setEntryFilter(id);
              setTab("ledger");
            }}
          />
        ) : (
          <LedgerView entryFilter={entryFilter} onClearEntryFilter={() => setEntryFilter("")} />
        )}
      </main>
    </div>
  );
}
