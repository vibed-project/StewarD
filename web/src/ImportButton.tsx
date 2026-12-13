import { useRef, useState } from "react";
import { api, errorMessage } from "./api";
import type { ImportResult } from "./types";

/** Imports an export file into the user's own, empty profile (spec/export.md, Import). */
export function ImportButton({ onDone }: { onDone: () => void }) {
  const input = useRef<HTMLInputElement>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<ImportResult | null>(null);

  const run = async (file: File) => {
    setBusy(true);
    setError("");
    setResult(null);
    try {
      setResult(await api.importFile(await file.text()));
      onDone();
    } catch (e) {
      setError(errorMessage(e));
    } finally {
      setBusy(false);
      if (input.current) input.current.value = "";
    }
  };

  return (
    <div className="import">
      <input
        ref={input}
        type="file"
        accept="application/json,.json"
        hidden
        aria-label="Export file to import"
        onChange={(e) => {
          const f = e.target.files?.[0];
          if (f) void run(f);
        }}
      />
      <button className="secondary" onClick={() => input.current?.click()} disabled={busy}>
        {busy ? "Importing…" : "Import an export…"}
      </button>
      {error && (
        <span className="error small" role="alert">
          {" "}
          {error}
        </span>
      )}
      {result && (
        <p className="small" role="status">
          Imported {result.entries} {result.entries === 1 ? "entry" : "entries"} ({result.versions}{" "}
          {result.versions === 1 ? "version" : "versions"}) from {result.from}
          {result.skipped.length > 0 && `, skipped ${result.skipped.length} org and team versions`}. Connect and approve your
          agents again: keys and grants are not imported.
        </p>
      )}
    </div>
  );
}
