import { useCallback, useRef, useState } from "react";
import { apiJson, type Agent } from "@/lib/api";
import { LOCAL_ENV } from "@/lib/connection-client";
import { bodylessTargetTail, targetTail } from "@/lib/session-ref";
import { useCustomizeRefresh } from "@/hooks/use-customize-refresh";
import { tServer } from "@amadeus/chat-core/i18n";

export interface AdminAgent extends Agent {
  persona: string;
  task: string;
  account_id: string | null;
  model: string | null;
  extra_args: string[];
  allow_local_fallback: boolean;
  skill_ids: string[];
  agent_type: string | null;
  filesystem_access: string | null;
  approval_mode?: "ask" | "auto_risky" | "full_auto";
  workspace_mode: string | null;
  delegation_enabled: boolean;
  delegation_allowed_agents: string[];
  memory_read_scopes: string[];
  memory_write_policy: string | null;
  // Older backends omit it; read as false.
  memory_isolated?: boolean;
  secret_ids: string[];
  delegation_max_depth: number | null;
  timeout_seconds: number | null;
  max_turns: number | null;
  gateway_synced: boolean;
}

type AgentsStatus = "loading" | "ready" | "error";

function errorText(error: unknown): string {
  return tServer(error instanceof Error ? error.message : String(error));
}

// `env`: this computer ("local") or a server id. Every request goes there, and an answer from an environment
// that is no longer the current one is dropped.
export function useAgentsAdmin(env: string = LOCAL_ENV) {
  const [agents, setAgents] = useState<AdminAgent[]>([]);
  const [status, setStatus] = useState<AgentsStatus>("loading");
  const requestId = useRef(0);
  const mutationVersion = useRef(0);
  const currentEnv = useRef(env);
  currentEnv.current = env;

  const refresh = useCallback(async (): Promise<boolean> => {
    const current = ++requestId.current;
    const currentMutationVersion = mutationVersion.current;
    try {
      const rows = await apiJson<AdminAgent[]>("backend", "GET", "/agents", ...bodylessTargetTail(env));
      if (currentEnv.current !== env || current !== requestId.current || currentMutationVersion !== mutationVersion.current) return false;
      setAgents(rows);
      setStatus("ready");
      return true;
    } catch {
      if (currentEnv.current === env && current === requestId.current && currentMutationVersion === mutationVersion.current) setStatus("error");
      return false;
    }
  }, [env]);

  useCustomizeRefresh(refresh);

  const setDisabled = useCallback(async (agent: AdminAgent, disabled: boolean) => {
    mutationVersion.current += 1;
    setAgents((current) => current.map((row) => row.id === agent.id ? { ...row, disabled } : row));
    try {
      await apiJson<AdminAgent>("backend", "PUT", `/agents/${encodeURIComponent(agent.id)}`, { disabled }, ...targetTail(env));
    } catch (error) {
      setAgents((current) => current.map((row) => row.id === agent.id ? { ...row, disabled: agent.disabled } : row));
      throw new Error(errorText(error));
    } finally {
      mutationVersion.current += 1;
    }
    await refresh();
  }, [env, refresh]);

  const remove = useCallback(async (agent: AdminAgent) => {
    mutationVersion.current += 1;
    try {
      await apiJson<{ status: string }>("backend", "DELETE", `/agents/${encodeURIComponent(agent.id)}`, ...bodylessTargetTail(env));
      setAgents((current) => current.filter((row) => row.id !== agent.id));
    } catch (error) {
      throw new Error(errorText(error));
    } finally {
      mutationVersion.current += 1;
    }
    await refresh();
  }, [env, refresh]);

  return { agents, status, setDisabled, remove, refresh };
}
