import { useState } from "react";
import { api, errorMessage } from "./api";
import type { Space } from "./types";

/** Downloads an export of a space (spec/export.md). */
export function ExportButton({ space, label }: { space: Space; label: string }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const run = async () => {
    setBusy(true);
    setError("");
    try {
      const { blob, filename } = await api.exportFile(space);
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = filename;
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    } catch (e) {
      setError(errorMessage(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <span className="export">
      <button className="secondary" onClick={() => void run()} disabled={busy}>
        {busy ? "Exporting…" : label}
      </button>
      {error && (
        <span className="error small" role="alert">
          {" "}
          {error}
        </span>
      )}
    </span>
  );
}
