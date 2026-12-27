import { useCallback, useEffect, useRef, useState } from "react";
import { fetchHooksList, type HooksList } from "@/lib/hooks-list";

export type HooksListState =
  | { kind: "loading" }
  | { kind: "missing" }
  | { kind: "error" }
  | { kind: "ready"; value: HooksList };

export function useHooksList() {
  const [state, setState] = useState<HooksListState>({ kind: "loading" });
  // Only the latest request may answer; unmounting retires them all.
  const latest = useRef(0);

  // A reload keeps what is on screen until the answer arrives.
  const load = useCallback(async () => {
    const request = ++latest.current;
    try {
      const value = await fetchHooksList();
      if (request === latest.current) setState({ kind: "ready", value });
    } catch (error) {
      // A gateway that predates the list has no endpoint.
      const missing = (error as { status?: number }).status === 404;
      if (request === latest.current) setState(missing ? { kind: "missing" } : { kind: "error" });
    }
  }, []);
  useEffect(() => {
    void load();
    return () => { latest.current++; };
  }, [load]);

  return { state, reload: load };
}
