import { useCallback, useEffect, useRef, useState } from "react";
import { apiJson } from "@/lib/api";
import { bodylessTargetTail } from "@/lib/session-ref";
import { t } from "@amadeus/chat-core/i18n";

export interface AgentPermission {
  // Empty for an old entry that applies to every agent.
  agent_id: string;
  signature: string;
  summary?: string;
  granted_at: string;
}

interface AllowlistResponse {
  entries: AgentPermission[];
}

export interface AgentPermissionsState {
  entries: AgentPermission[];
  loading: boolean;
  error: string | null;
  revoking: string | null;
  revoke: (entry: AgentPermission) => Promise<boolean>;
}

export const permissionKey = (entry: Pick<AgentPermission, "agent_id" | "signature">) => `${entry.agent_id}\u001f${entry.signature}`;

function errorMessage(error: unknown): string {
  return error instanceof Error && error.message ? error.message : t("İstek başarısız oldu");
}

// The standing "always allow" permissions the gateway keeps for one agent, plus
// the global ones that apply to every agent. Revoking is exact to the
// (agent_id, signature) pair the gate matches on.
export function useAgentPermissions(agentId: string | null, env = "local"): AgentPermissionsState {
  const [entries, setEntries] = useState<AgentPermission[]>([]);
  const [loading, setLoading] = useState(Boolean(agentId));
  const [error, setError] = useState<string | null>(null);
  const [revoking, setRevoking] = useState<string | null>(null);
  const requestId = useRef(0);

  useEffect(() => {
    const current = ++requestId.current;
    if (!agentId) {
      setEntries([]);
      setLoading(false);
      setError(null);
      return;
    }
    setLoading(true);
    setError(null);
    apiJson<AllowlistResponse>("gateway", "GET", `/v1/harness/allowlist?agent_id=${encodeURIComponent(agentId)}`, ...bodylessTargetTail(env))
      .then((response) => {
        if (current !== requestId.current) return;
        setEntries(Array.isArray(response.entries) ? response.entries : []);
        setLoading(false);
      })
      .catch((cause: unknown) => {
        if (current !== requestId.current) return;
        setError(errorMessage(cause));
        setLoading(false);
      });
    return () => { requestId.current += 1; };
  }, [agentId, env]);

  const revoke = useCallback(async (entry: AgentPermission): Promise<boolean> => {
    const key = permissionKey(entry);
    setRevoking(key);
    setError(null);
    try {
      await apiJson<void>("gateway", "DELETE",
        `/v1/harness/allowlist?agent_id=${encodeURIComponent(entry.agent_id)}&signature=${encodeURIComponent(entry.signature)}`, ...bodylessTargetTail(env));
      setEntries((current) => current.filter((item) => permissionKey(item) !== key));
      return true;
    } catch (cause) {
      setError(errorMessage(cause));
      return false;
    } finally {
      setRevoking(null);
    }
  }, [env]);

  return { entries, loading, error, revoking, revoke };
}
