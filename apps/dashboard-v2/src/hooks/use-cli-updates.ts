import { useCallback, useEffect, useRef, useState } from "react";
import { markBrandCatalogStale } from "@/lib/brand-catalog-events";
import { checkCliUpdates, fetchCliUpdates, installCliTool, type CliUpdatesResponse } from "@/lib/cli-updates";
import { tServer } from "@amadeus/chat-core/i18n";

export type CliUpdatesState =
  | { kind: "loading" }
  | { kind: "missing" }
  | { kind: "error"; message: string }
  | { kind: "ready"; value: CliUpdatesResponse };

// Which update each tool was last seen at, for the whole session: a tool whose updated_at moved got new models.
const seenUpdates = new Map<string, string>();

export function noteCliUpdates(response: CliUpdatesResponse): void {
  for (const tool of response.tools) {
    const stamp = tool.updated_at ?? "";
    if (!stamp || seenUpdates.get(tool.tool) === stamp) continue;
    seenUpdates.set(tool.tool, stamp);
    markBrandCatalogStale(tool.tool);
  }
}

export function resetSeenCliUpdates(): void {
  seenUpdates.clear();
}

function errorText(error: unknown): string {
  return tServer(error instanceof Error ? error.message : String(error));
}

export function useCliUpdates() {
  const [state, setState] = useState<CliUpdatesState>({ kind: "loading" });
  const [checking, setChecking] = useState(false);
  const [installing, setInstalling] = useState<string | null>(null);
  const [checkError, setCheckError] = useState<string | null>(null);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  const load = useCallback(async () => {
    // A re-read keeps what is on screen until the new answer is here.
    setState((current) => current.kind === "ready" ? current : { kind: "loading" });
    try {
      const value = await fetchCliUpdates();
      noteCliUpdates(value);
      if (mounted.current) setState({ kind: "ready", value });
    } catch (error) {
      // A gateway that predates the endpoint has nothing to show.
      const missing = (error as { status?: number }).status === 404;
      if (mounted.current) setState(missing ? { kind: "missing" } : { kind: "error", message: errorText(error) });
    }
  }, []);
  useEffect(() => { void load(); }, [load]);

  const run = useCallback(async (ask: () => Promise<CliUpdatesResponse>, tool: string | null) => {
    setChecking(true);
    setInstalling(tool);
    setCheckError(null);
    try {
      const value = await ask();
      noteCliUpdates(value);
      if (mounted.current) setState({ kind: "ready", value });
    } catch (error) {
      if (mounted.current) setCheckError(errorText(error));
    } finally {
      if (mounted.current) { setChecking(false); setInstalling(null); }
    }
  }, []);
  const check = useCallback(() => run(checkCliUpdates, null), [run]);
  const install = useCallback((tool: string) => run(() => installCliTool(tool), tool), [run]);

  return { state, checking, installing, checkError, check, install, reload: load };
}
