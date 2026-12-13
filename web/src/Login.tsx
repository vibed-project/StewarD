import { useState } from "react";
import { api, errorMessage } from "./api";

/** Reads #login=<token> once and removes it from the address bar. */
export function takeLoginToken(): string | null {
  const m = /^#login=(stwa_[a-z2-7]{52})$/.exec(location.hash);
  if (location.hash.startsWith("#login=")) {
    history.replaceState(null, "", location.pathname + location.search);
  }
  return m?.[1] ?? null;
}

export function Login({ onLoggedIn, failed }: { onLoggedIn: () => void; failed: boolean }) {
  const [token, setToken] = useState("");
  const [error, setError] = useState(failed ? "That login link is not valid for this StewarD. Run stewardd ui again." : "");

  return (
    <section className="login">
      <h2>Open StewarD</h2>
      <p>
        StewarD only answers you, not the agents on this machine. Run this in a terminal and open the link it prints:
      </p>
      <pre>
        <code>stewardd ui</code>
      </pre>
      <details>
        <summary className="small">Or paste the admin token</summary>
        <form
          className="form-row"
          onSubmit={async (e) => {
            e.preventDefault();
            try {
              await api.login(token.trim());
              setToken("");
              onLoggedIn();
            } catch (err) {
              setError(errorMessage(err));
            }
          }}
        >
          <input
            type="password"
            autoComplete="off"
            placeholder="stwa_…"
            value={token}
            onChange={(e) => setToken(e.target.value)}
            aria-label="admin token"
          />
          <button type="submit" disabled={!token.trim()}>
            Open
          </button>
        </form>
        <p className="muted small">The token is in admin.token next to your StewarD database.</p>
      </details>
      {error && (
        <p className="small error-text" role="alert">
          {error}
        </p>
      )}
    </section>
  );
}

/** Shared mode: sign in through the organization's identity provider. */
export function SharedLogin() {
  return (
    <section className="login">
      <h2>Sign in to StewarD</h2>
      <p>
        StewarD keeps your profile for AI agents: what they may know about you, and a record of every read. Sign in with
        your organization account.
      </p>
      <p>
        <a className="button" href="/v1/auth/login">
          Sign in
        </a>
      </p>
    </section>
  );
}
