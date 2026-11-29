export function formatTime(iso: string): string {
  const d = new Date(iso);
  return d.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "medium" });
}

export function shortHash(h: string): string {
  return h.slice(0, 12) + "…";
}

/** Groups a 16-character key fingerprint in fours, as stewardd prints it. */
export function formatFingerprint(fp: string): string {
  return fp.match(/.{1,4}/g)?.join("-") ?? fp;
}
