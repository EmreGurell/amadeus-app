import { useCallback, useEffect, useRef, useState } from "react";
import { useCustomizeRefresh } from "@/hooks/use-customize-refresh";
import { apiJson } from "@/lib/api";
import { bodylessTargetTail } from "@/lib/session-ref";

interface VaultScopesResponse {
  scopes: string[];
}

interface VaultScopesState {
  scopes: string[];
  loading: boolean;
  error: boolean;
}

export function useVaultScopes(env = "local"): VaultScopesState {
  const [state, setState] = useState<VaultScopesState>({ scopes: [], loading: true, error: false });
  const requestId = useRef(0);

  const refresh = useCallback(async (): Promise<boolean> => {
    const current = ++requestId.current;
    setState((previous) => ({ ...previous, loading: true, error: false }));
    try {
      const response = await apiJson<VaultScopesResponse>("gateway", "GET", "/v1/vault/scopes", ...bodylessTargetTail(env));
      if (!Array.isArray(response.scopes) || !response.scopes.every((scope) => typeof scope === "string")) {
        throw new Error("Invalid vault scopes response");
      }
      if (current !== requestId.current) return false;
      setState({ scopes: response.scopes, loading: false, error: false });
      return true;
    } catch {
      if (current === requestId.current) {
        setState((previous) => ({ ...previous, loading: false, error: true }));
      }
      return false;
    }
  }, [env]);

  useCustomizeRefresh(refresh, ["gateway"]);
  useEffect(() => () => { requestId.current += 1; }, []);

  return state;
}
