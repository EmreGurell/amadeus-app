import { useCallback, useRef, useState } from "react";
import { ApiError, apiJson, type PluginMarketplace } from "@/lib/api";
import { useCustomizeRefresh } from "@/hooks/use-customize-refresh";

// Fetching a list from its address (a git clone) can take a minute.
const LIST_TIMEOUT_MS = 90_000;

// Lists are read from the local backend only; the address behind a list is
// fetched by "add" and "refresh" alone, never by this hook on its own.
export function usePluginMarketplaces() {
  const [lists, setLists] = useState<PluginMarketplace[]>([]);
  const [status, setStatus] = useState<"loading" | "ready" | "error">("loading");
  const [syncError, setSyncError] = useState(false);
  const requestId = useRef(0);

  const refresh = useCallback(async (): Promise<boolean> => {
    const current = ++requestId.current;
    try {
      const rows = await apiJson<PluginMarketplace[]>("backend", "GET", "/plugins/marketplaces");
      if (current !== requestId.current) return false;
      // An older backend has no such route; keep the list empty then.
      setLists(Array.isArray(rows) ? rows : []);
      setSyncError(false);
      setStatus("ready");
      return true;
    } catch (reason) {
      // Rows already on the screen stay; an older backend has no such route, which is an empty store.
      if (current === requestId.current) setStatus((was) => was === "ready" || (reason instanceof ApiError && reason.status === 404) ? "ready" : "error");
      return false;
    }
  }, []);

  useCustomizeRefresh(refresh);

  // The change itself succeeded: the answer (or, for a removal, the id) fixes the row at once, and a failed read
  // afterwards is shown instead of swallowed, with a way to read again.
  const settle = useCallback(async (change: (rows: PluginMarketplace[]) => PluginMarketplace[]) => {
    // A read that started before the change would bring the old rows back.
    requestId.current++;
    setLists(change);
    setSyncError(!(await refresh()));
  }, [refresh]);

  const add = useCallback(async (source: string) => {
    const view = await apiJson<PluginMarketplace>("backend", "POST", "/plugins/marketplaces", { source }, LIST_TIMEOUT_MS);
    await settle((rows) => (view?.id ? [...rows.filter((row) => row.id !== view.id), view] : rows));
  }, [settle]);

  const reload = useCallback(async (list: PluginMarketplace) => {
    const view = await apiJson<PluginMarketplace>("backend", "POST", `/plugins/marketplaces/${encodeURIComponent(list.id)}/refresh`, undefined, LIST_TIMEOUT_MS);
    await settle((rows) => (view?.id === list.id ? rows.map((row) => (row.id === list.id ? view : row)) : rows));
  }, [settle]);

  const remove = useCallback(async (list: PluginMarketplace) => {
    await apiJson("backend", "DELETE", `/plugins/marketplaces/${encodeURIComponent(list.id)}`);
    await settle((rows) => rows.filter((row) => row.id !== list.id));
  }, [settle]);

  const retry = useCallback(async () => { setSyncError(!(await refresh())); }, [refresh]);

  return { lists, status, refresh, add, reload, remove, retry, syncError };
}
