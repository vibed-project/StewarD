import { useState } from "react";
import { api, errorMessage } from "./api";
import { useSession } from "./session";

/** Shared mode: a user erases their own account for good (spec/export.md, Erase). */
export function EraseAccount() {
  const me = useSession();
  const [open, setOpen] = useState(false);
  const [typed, setTyped] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const ownerId = me.user?.owner_id;
  if (me.mode !== "shared" || !ownerId) return null;

  const erase = async () => {
    setBusy(true);
    try {
      await api.eraseMe(ownerId);
      window.location.assign("/");
    } catch (e) {
      setError(errorMessage(e));
      setBusy(false);
    }
  };

  return (
    <div className="erase-account">
      {!open ? (
        <button className="link danger" onClick={() => setOpen(true)}>
          Erase my account…
        </button>
      ) : (
        <div className="banner error" role="alertdialog" aria-label="Erase your account">
          <p>
            <strong>Erase your account for good?</strong> Your entries with every version, your agents and their keys,
            grants, requests, suggestions and this ledger are deleted, and you are signed out. Org and team entries stay.
            Signing in again starts an empty account. Export first if you want a copy. This cannot be undone.
          </p>
          {error && <p role="alert">{error}</p>}
          <label>
            Type <code>erase</code> to confirm{" "}
            <input value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" aria-label="Type erase to confirm" />
          </label>{" "}
          <button className="danger" disabled={typed !== "erase" || busy} onClick={() => void erase()}>
            Erase my account
          </button>{" "}
          <button
            className="link"
            onClick={() => {
              setOpen(false);
              setTyped("");
            }}
          >
            Keep it
          </button>
        </div>
      )}
    </div>
  );
}
