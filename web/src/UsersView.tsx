import { useCallback, useEffect, useState } from "react";
import { api, errorMessage } from "./api";
import { formatTime } from "./format";
import { useSession } from "./session";
import type { User } from "./types";

/** Org admins: who has signed in, and disabling a user (spec/shared-mode.md). No profile or ledger data. */
export function UsersView() {
  const me = useSession();
  const [users, setUsers] = useState<User[] | null>(null);
  const [error, setError] = useState("");
  const [confirming, setConfirming] = useState<string | null>(null);
  const [erasing, setErasing] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      setUsers(await api.users());
      setError("");
    } catch (e) {
      setError(errorMessage(e));
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const setDisabled = async (u: User, disabled: boolean) => {
    try {
      await api.setUserDisabled(u.owner_id, disabled);
      setConfirming(null);
      await load();
    } catch (e) {
      setError(errorMessage(e));
    }
  };

  const eraseUser = async (u: User) => {
    try {
      await api.eraseUser(u.owner_id);
      setErasing(null);
      await load();
    } catch (e) {
      setError(errorMessage(e));
    }
  };

  if (users === null && !error) return <p className="muted">Loading…</p>;
  return (
    <section>
      <p className="muted">
        Everyone who has signed in. Team and roles come from their groups at their last sign-in. You see no one's profile,
        agents or ledger. Disabling a user signs them out and their agents receive nothing until you enable them again.
        Erasing a disabled user deletes everything of theirs for good (offboarding); they stay disabled.
      </p>
      {error && (
        <div className="banner error" role="alert">
          {error}
        </div>
      )}
      <table className="agents-table users">
        <thead>
          <tr>
            <th>Name</th>
            <th>Team</th>
            <th>Roles</th>
            <th>Last sign-in</th>
            <th />
          </tr>
        </thead>
        <tbody>
          {(users ?? []).map((u) => (
            <tr key={u.owner_id} className={u.disabled ? "disabled" : ""}>
              <td title={u.owner_id}>
                {u.name || <span className="muted">erased</span>}
                {u.owner_id === me.user?.owner_id && <span className="muted small"> (you)</span>}
              </td>
              <td>{u.team_ids?.length ? u.team_ids.join(", ") : <span className="muted">none</span>}</td>
              <td>{u.roles.length ? u.roles.join(", ") : <span className="muted">member</span>}</td>
              <td>{formatTime(u.last_login_at)}</td>
              <td>
                {u.disabled && erasing === u.owner_id ? (
                  <>
                    <span className="small">Erase all of {u.name || "this user"}'s data for good?</span>{" "}
                    <button className="link danger" onClick={() => void eraseUser(u)}>
                      Erase
                    </button>
                    <button className="link" onClick={() => setErasing(null)}>
                      Keep
                    </button>
                  </>
                ) : u.disabled ? (
                  <>
                    <span className="chip sens-restricted">disabled</span>{" "}
                    <button className="link" onClick={() => void setDisabled(u, false)}>
                      Enable
                    </button>
                    {u.name !== "" && (
                      <button className="link danger" onClick={() => setErasing(u.owner_id)}>
                        Erase
                      </button>
                    )}
                  </>
                ) : u.owner_id === me.user?.owner_id ? null : confirming === u.owner_id ? (
                  <>
                    <span className="small">Disable {u.name}?</span>{" "}
                    <button className="link danger" onClick={() => void setDisabled(u, true)}>
                      Disable
                    </button>
                    <button className="link" onClick={() => setConfirming(null)}>
                      Keep
                    </button>
                  </>
                ) : (
                  <button className="link danger" onClick={() => setConfirming(u.owner_id)}>
                    Disable
                  </button>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  );
}
