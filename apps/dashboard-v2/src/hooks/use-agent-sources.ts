import { useCallback, useEffect, useRef, useState } from "react";
import { apiJsonWithTimeout, type DashboardSkill, type SkillConnection } from "@/lib/api";

const SOURCE_CHECK_TIMEOUT_MS = 10_000;
const SOURCE_LOAD_TIMEOUT_MS = 15_000;
const MAX_PANEL_SOURCES = 5;
let checkedAgentId: string | null = null;
const checkedConnections = new Map<string, Promise<boolean>>();

export type SourceConnectionStatus = boolean | "loading";

interface AgentSkillAssignment {
  id: string;
  active: boolean;
}

export interface AgentSourcesState {
  agentId: string | null;
  kind: "idle" | "loading" | "ok" | "error";
  sources: DashboardSkill[];
  connectivity: Record<string, SourceConnectionStatus>;
}

function connectionKey(connection: SkillConnection): string {
  return JSON.stringify(connection, (_key, value: unknown) => {
    if (value && typeof value === "object" && !Array.isArray(value)) {
      return Object.fromEntries(Object.entries(value as Record<string, unknown>).sort(([a], [b]) => a.localeCompare(b)));
    }
    return value;
  });
}

function testConnection(connection: SkillConnection, signal: AbortSignal): Promise<boolean> {
  return apiJsonWithTimeout<{ connected: boolean }>(
    "gateway",
    "POST",
    "/v1/skills/test-connection",
    { connection },
    SOURCE_CHECK_TIMEOUT_MS,
    signal,
  ).then((result) => result.connected).catch(() => false);
}

export function useAgentSources(agentId: string | null) {
  const [state, setState] = useState<AgentSourcesState>({
    agentId,
    kind: agentId ? "loading" : "idle",
    sources: [],
    connectivity: {},
  });
  const requestSequence = useRef(0);

  const load = useCallback(async (signal: AbortSignal) => {
    const sequence = ++requestSequence.current;
    if (!agentId) {
      setState({ agentId: null, kind: "idle", sources: [], connectivity: {} });
      return;
    }
    // The same agent's list stays on screen while it is read again (every time the window gets the focus).
    setState((previous) => previous.agentId === agentId && previous.kind === "ok" ? previous
      : { agentId, kind: "loading", sources: [], connectivity: {} });
    try {
      const [assignments, catalog] = await Promise.all([
        apiJsonWithTimeout<AgentSkillAssignment[]>("backend", "GET", `/agents/${encodeURIComponent(agentId)}/skills`, undefined, SOURCE_LOAD_TIMEOUT_MS, signal),
        apiJsonWithTimeout<DashboardSkill[]>("backend", "GET", "/skills", undefined, SOURCE_LOAD_TIMEOUT_MS, signal),
      ]);
      if (sequence !== requestSequence.current) return;
      const activeIds = new Set(assignments.filter((row) => row.active).map((row) => row.id));
      const sources = catalog.filter((skill) => skill.active && activeIds.has(skill.id));
      const visibleConnections = sources.slice(0, MAX_PANEL_SOURCES)
        .filter((skill): skill is DashboardSkill & { connection: SkillConnection } => skill.type === "mcp" && skill.connection !== null);
      const connectivity: Record<string, SourceConnectionStatus> = {};
      const pending = new Map<string, Promise<boolean>>();

      for (const source of visibleConnections) {
        const key = connectionKey(source.connection);
        let request = checkedConnections.get(key);
        if (!request) {
          request = testConnection(source.connection, signal);
          checkedConnections.set(key, request);
        }
        connectivity[source.id] = "loading";
        pending.set(key, request);
      }

      setState((previous) => ({ agentId, kind: "ok", sources, connectivity: previous.agentId !== agentId ? connectivity
        : Object.fromEntries(Object.entries(connectivity).map(([id, status]) => [id, previous.connectivity[id] ?? status])) }));
      for (const [key, request] of pending) {
        void request.then((connected) => {
          if (sequence !== requestSequence.current) return;
          setState((previous) => {
            if (previous.agentId !== agentId) return previous;
            const next = { ...previous.connectivity };
            for (const source of visibleConnections) {
              if (connectionKey(source.connection) === key) next[source.id] = connected;
            }
            return { ...previous, connectivity: next };
          });
        });
      }
    } catch {
      if (sequence === requestSequence.current) setState((previous) => previous.agentId === agentId && previous.kind === "ok" ? previous
        : { agentId, kind: "error", sources: [], connectivity: {} });
    }
  }, [agentId]);

  useEffect(() => {
    if (checkedAgentId !== agentId) {
      checkedConnections.clear();
      checkedAgentId = agentId;
    }
    const controller = new AbortController();
    const loadCurrentAgent = () => void load(controller.signal);
    const refreshConnections = () => {
      checkedConnections.clear();
      loadCurrentAgent();
    };
    loadCurrentAgent();
    window.addEventListener("focus", refreshConnections);
    return () => {
      requestSequence.current += 1;
      controller.abort();
      checkedConnections.clear();
      window.removeEventListener("focus", refreshConnections);
    };
  }, [agentId, load]);

  if (state.agentId !== agentId) {
    return {
      agentId,
      kind: agentId ? "loading" as const : "idle" as const,
      sources: [],
      connectivity: {} as Record<string, SourceConnectionStatus>,
    };
  }
  return state;
}
