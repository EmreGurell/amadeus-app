import { useCallback, useEffect, useRef, useState } from "react";
import { apiJson, type AccountStatus } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

export { hasActiveRoomBrandAccount } from "@/components/app/group-brand-data";

interface BrandAccountState {
  accounts: AccountStatus[];
  loading: boolean;
  error: string | null;
}

export function useGroupBrandAccounts(): BrandAccountState & { retry: () => void } {
  const [state, setState] = useState<BrandAccountState>({ accounts: [], loading: true, error: null });
  const [retryGeneration, setRetryGeneration] = useState(0);
  const requestID = useRef(0);
  const retry = useCallback(() => setRetryGeneration((generation) => generation + 1), []);

  const load = useCallback(async () => {
    const current = ++requestID.current;
    setState((previous) => ({ ...previous, loading: true, error: null }));
    try {
      const accounts = await apiJson<AccountStatus[]>("backend", "GET", "/accounts");
      if (requestID.current === current) setState({ accounts, loading: false, error: null });
    } catch (error) {
      if (requestID.current === current) {
        setState((previous) => ({ ...previous, loading: false, error: error instanceof Error ? error.message : t("Hesap durumu alınamadı") }));
      }
    }
  }, []);

  useEffect(() => {
    void load();
    const interval = window.setInterval(() => void load(), 5_000);
    return () => { requestID.current += 1; window.clearInterval(interval); };
  }, [load, retryGeneration]);

  return { ...state, retry };
}
