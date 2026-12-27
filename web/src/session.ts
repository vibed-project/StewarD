import { createContext, useContext } from "react";
import type { Me, Space } from "./types";
import { OWN } from "./types";

/** Who is signed in and how the server runs; local mode has no user. */
export const SessionContext = createContext<Me>({ mode: "local" });

export const useSession = () => useContext(SessionContext);

/** The spaces whose entries can appear in this user's reads, own first. */
export function readableSpaces(me: Me): Space[] {
  if (me.mode !== "shared") return [OWN];
  const out: Space[] = [OWN, { kind: "org" }];
  for (const t of me.user?.team_ids ?? []) out.push({ kind: "team", team: t });
  return out;
}
