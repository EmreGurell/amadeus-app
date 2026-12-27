import { useCallback, useRef, useState } from "react";
import { apiJson, type DashboardPlugin } from "@/lib/api";
import { useCustomizeRefresh } from "@/hooks/use-customize-refresh";

export function usePlugins() {
  const [plugins, setPlugins] = useState<DashboardPlugin[]>([]);
  const requestId = useRef(0);

  const refresh = useCallback(async (): Promise<boolean> => {
    const current = ++requestId.current;
    try {
      const rows = await apiJson<DashboardPlugin[]>("backend", "GET", "/plugins");
      if (current !== requestId.current) return false;
      // An older backend has no such route; keep the list empty then.
      setPlugins(Array.isArray(rows) ? rows : []);
      return true;
    } catch {
      return false;
    }
  }, []);

  useCustomizeRefresh(refresh);

  const setActive = useCallback(async (plugin: DashboardPlugin, active: boolean) => {
    await apiJson("backend", "PATCH", `/plugins/${encodeURIComponent(plugin.id)}`, { active });
  }, []);

  const remove = useCallback(async (plugin: DashboardPlugin) => {
    await apiJson("backend", "DELETE", `/plugins/${encodeURIComponent(plugin.id)}`);
  }, []);

  return { plugins, refresh, setActive, remove };
}
