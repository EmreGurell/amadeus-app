import { useCallback, useRef, useState } from "react";
import { apiJson } from "@/lib/api";
import { useCustomizeRefresh, type CustomizeRefreshResult } from "@/hooks/use-customize-refresh";

export interface VaultConfigStatus {
  configured: boolean;
  repo_url: string;
}

export interface VaultSyncStatus {
  last_synced_at: string | null;
  last_commit_at: string | null;
  last_success_at: string | null;
  last_attempt_at: string | null;
  last_error: string;
  in_progress: boolean;
  repo_url: string;
  branch: string;
  clone_path: string;
}

export interface PendingMemoryProposal {
  id: string;
  kind: string;
  proposed_content: string;
  created_at: string;
  target_path?: string;
  task?: { original_line: string; completed_line: string };
}

export type ResourceState<T> =
  | { kind: "loading" }
  | { kind: "ready"; value: T }
  | { kind: "error" };

export function useMemoryStatus() {
  const [vaultConfig, setVaultConfig] = useState<ResourceState<VaultConfigStatus>>({ kind: "loading" });
  const [syncStatus, setSyncStatus] = useState<ResourceState<VaultSyncStatus>>({ kind: "loading" });
  const [pending, setPending] = useState<ResourceState<PendingMemoryProposal[]>>({ kind: "loading" });
  const requestId = useRef(0);

  const refresh = useCallback(async (): Promise<CustomizeRefreshResult> => {
    const current = ++requestId.current;
    const [configResult, syncResult, pendingResult] = await Promise.allSettled([
      apiJson<VaultConfigStatus>("gateway", "GET", "/v1/config/vault"),
      apiJson<VaultSyncStatus>("gateway", "GET", "/v1/vault/sync-status"),
      apiJson<PendingMemoryProposal[]>("gateway", "GET", "/v1/memory/pending"),
    ]);
    if (current !== requestId.current) return { backend: false, gateway: false };

    setVaultConfig(configResult.status === "fulfilled"
      ? { kind: "ready", value: configResult.value } : { kind: "error" });
    setSyncStatus(syncResult.status === "fulfilled"
      ? { kind: "ready", value: syncResult.value } : { kind: "error" });
    setPending(pendingResult.status === "fulfilled"
      ? { kind: "ready", value: pendingResult.value } : { kind: "error" });
    return {
      gateway: configResult.status === "fulfilled" && syncResult.status === "fulfilled" && pendingResult.status === "fulfilled",
    };
  }, []);

  useCustomizeRefresh(refresh, ["gateway"]);

  return { vaultConfig, syncStatus, pending, refresh };
}
