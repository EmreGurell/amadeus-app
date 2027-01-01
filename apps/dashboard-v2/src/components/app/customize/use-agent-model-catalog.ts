import { isBridgeCliBrand } from "@/lib/provider-brands";
import { useCallback, useEffect, useState } from "react";
import type { ModelCatalogEntry } from "@/lib/api";
import { apiErrorText } from "@/components/app/customize/agent-dialog-helpers";
import { fetchModelCatalog, readModelCatalog } from "@/components/app/model-picker";

// `apiBrand`: an OpenAI compatible provider (catalog kind "api"), which has a list of its own too.
// `env`: whose accounts these are ("local", or a server id); account ids repeat between environments.
export function useAgentModelCatalog(open: boolean, brand: string, accountId: string, accountActive: boolean, apiBrand = false, env = "local") {
  const [models, setModels] = useState<ModelCatalogEntry[]>([]);
  const [state, setState] = useState<"idle" | "loading" | "ready" | "error">("idle");
  const [error, setError] = useState<string | null>(null);
  const [retryCount, setRetryCount] = useState(0);
  const retry = useCallback(() => setRetryCount((value) => value + 1), []);

  useEffect(() => {
    if (!open || (!isBridgeCliBrand(brand) && !apiBrand) || !accountId || !accountActive) {
      setModels([]);
      setState("idle");
      setError(null);
      return;
    }
    let live = true;
    const cached = readModelCatalog(brand, accountId, env);
    if (cached) {
      setModels(cached.models);
      setState("ready");
      setError(null);
      return () => { live = false; };
    }
    setModels([]);
    setState("loading");
    setError(null);
    void fetchModelCatalog(brand, accountId, env).then((result) => {
      if (live) {
        setModels(result.models);
        setState("ready");
      }
    }).catch((cause: unknown) => {
      if (live) {
        setError(apiErrorText(cause));
        setState("error");
      }
    });
    return () => { live = false; };
  }, [accountActive, accountId, apiBrand, brand, env, open, retryCount]);

  return { models, state, error, retry };
}
