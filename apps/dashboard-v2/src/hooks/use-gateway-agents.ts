import { useCallback, useEffect, useRef, useState } from "react";
import { apiJson, onGatewayReady, type Agent } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

interface GatewayAgentsState {
  agents: Agent[];
  loading: boolean;
  error: string | null;
}

function errorText(error: unknown): string {
  return error instanceof Error ? error.message : t("Amadeus servisine ulaşılamadı");
}

export function useGatewayAgents(refreshKey?: string): GatewayAgentsState & {
  retry: () => void;
  refresh: () => Promise<Agent[] | null>;
} {
  const [state, setState] = useState<GatewayAgentsState>({ agents: [], loading: true, error: null });
  const [retryGeneration, setRetryGeneration] = useState(0);
  const requestID = useRef(0);
  const retry = useCallback(() => setRetryGeneration((generation) => generation + 1), []);

  const load = useCallback(async (): Promise<Agent[] | null> => {
    const currentRequest = ++requestID.current;
    setState((current) => ({ ...current, loading: true, error: null }));
    try {
      const agents = await apiJson<Agent[]>("gateway", "GET", "/v1/agents");
      if (requestID.current !== currentRequest) return null;
      setState({ agents, loading: false, error: null });
      return agents;
    } catch (error) {
      if (requestID.current === currentRequest) {
        setState((current) => ({ ...current, loading: false, error: errorText(error) }));
      }
      return null;
    }
  }, []);

  useEffect(() => {
    let live = true;
    let unlisten: (() => void) | undefined;
    void onGatewayReady(() => { if (live) void load(); }).then((stop) => {
      if (!live) {
        stop();
        return;
      }
      unlisten = stop;
      void load();
    });
    return () => {
      live = false;
      unlisten?.();
      requestID.current += 1;
    };
  }, [load, refreshKey, retryGeneration]);

  return { ...state, retry, refresh: load };
}
