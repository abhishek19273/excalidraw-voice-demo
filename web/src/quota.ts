/** What the visitor has left today, kept in step with the gateway's ledger. */
import { useCallback, useEffect, useState } from "react";

import { fetchStanding } from "./voqalize";
import type { Standing } from "./voqalize";

export function useStanding() {
  const [standing, setStanding] = useState<Standing | null>(null);

  const refresh = useCallback(async () => {
    try {
      setStanding(await fetchStanding());
    } catch {
      // The button still works without the numbers; the gateway decides anyway.
    }
  }, []);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  return { standing, setStanding, refresh };
}

export const clock = (seconds: number) =>
  `${Math.floor(seconds / 60)}:${String(Math.max(0, seconds) % 60).padStart(2, "0")}`;

export const timeOfDay = (unix: number) =>
  new Date(unix * 1000).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
