import { useCallback, useEffect, useRef, useState } from "react";
import { apiJson, type ModelCatalogResponse } from "@/lib/api";
import { isSummaryChatModel, saveError, sourceModelKey } from "@/hooks/use-search-settings";
import { t } from "@amadeus/chat-core/i18n";

// The native loop's compaction model (H3.2a): the gateway's /v1/task-models/compaction.
export interface CompactionSetting { account_id: string; model: string; context_window?: number }
export interface CompactionAccount { id: string; brand: string; model?: string; leaves_machine: boolean }
export interface CompactionModelState {
  available: boolean;
  configured: CompactionSetting | null;
  status: "unset" | "ready" | "unusable";
  problem?: string;
  context_window?: number;
  window_source?: "setting" | "model";
  leaves_machine?: boolean;
  accounts: CompactionAccount[];
}
export interface CompactionChoice { account_id: string; model: string; brand: string; leaves_machine: boolean }

export const COMPACTION_MAIN = "__main__";
export const COMPACTION_PATH = "/v1/task-models/compaction";

// Each account's chat models from the gateway's catalog; an account whose catalog cannot be read still offers its
// own model, when it names one.
async function compactionChoices(accounts: CompactionAccount[]): Promise<CompactionChoice[]> {
  const results = await Promise.allSettled(accounts.map(async (account) => {
    const params = new URLSearchParams({ brand: account.brand, account_id: account.id });
    const catalog = await apiJson<ModelCatalogResponse>("gateway", "GET", `/v1/models?${params}`);
    return catalog.models.filter(isSummaryChatModel).map((model) => model.id);
  }));
  return accounts.flatMap((account, index) => {
    const result = results[index];
    const models = result.status === "fulfilled" ? result.value : [];
    const ids = models.length > 0 ? models : account.model ? [account.model] : [];
    return ids.map((model) => ({ account_id: account.id, model, brand: account.brand, leaves_machine: account.leaves_machine }));
  });
}

// parseWindow reads the window field: "" is none, anything else must be a whole positive number.
export function parseWindow(text: string): number | undefined | null {
  const value = text.replace(/[\s.,_]/g, "");
  if (value === "") return undefined;
  if (!/^\d+$/.test(value)) return null;
  return Number(value);
}

export function useCompactionModel() {
  const [state, setState] = useState<CompactionModelState | null>(null);
  const [choices, setChoices] = useState<CompactionChoice[]>([]);
  const [value, setValue] = useState(COMPACTION_MAIN);
  const [windowText, setWindowText] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const mounted = useRef(false);

  const apply = useCallback((next: CompactionModelState) => {
    setState(next);
    setValue(next.configured ? sourceModelKey(next.configured) : COMPACTION_MAIN);
    setWindowText(next.configured?.context_window ? String(next.configured.context_window) : "");
  }, []);

  useEffect(() => {
    mounted.current = true;
    let live = true;
    void apiJson<CompactionModelState>("gateway", "GET", COMPACTION_PATH).then(async (next) => {
      if (!live) return;
      apply(next);
      const list = await compactionChoices(next.accounts ?? []);
      if (live) setChoices(list);
    }).catch(() => { if (live) setError(t("Sıkıştırma modeli ayarı alınamadı.")); });
    return () => { live = false; mounted.current = false; };
  }, [apply]);

  const save = useCallback(async (body: CompactionSetting, fallback: string) => {
    setSaving(true); setError(null);
    try {
      const next = await apiJson<CompactionModelState>("gateway", "PUT", COMPACTION_PATH, body);
      if (mounted.current) apply(next);
    } catch (failure) {
      if (mounted.current) {
        if (state) apply(state);
        setError(saveError(failure, fallback));
      }
    } finally { if (mounted.current) setSaving(false); }
  }, [apply, state]);

  // A new model keeps the window only when it stays on the same model; the window belongs to the model.
  const change = useCallback(async (key: string) => {
    if (key === COMPACTION_MAIN) {
      setValue(key);
      await save({ account_id: "", model: "" }, t("Sıkıştırma modeli kaldırılamadı."));
      return;
    }
    const choice = choices.find((candidate) => sourceModelKey(candidate) === key);
    if (!choice) return;
    setValue(key);
    await save({ account_id: choice.account_id, model: choice.model }, t("Sıkıştırma modeli kaydedilemedi."));
  }, [choices, save]);

  const saveWindow = useCallback(async () => {
    const configured = state?.configured;
    if (!configured) return;
    const parsed = parseWindow(windowText);
    if (parsed === null) { setError(t("Bağlam penceresi bir tam sayı olmalı (token).")); return; }
    if (parsed === configured.context_window) return;
    await save({ account_id: configured.account_id, model: configured.model, ...(parsed !== undefined ? { context_window: parsed } : {}) },
      t("Bağlam penceresi kaydedilemedi."));
  }, [state, windowText, save]);

  const selected = state?.configured ? choices.find((choice) => sourceModelKey(choice) === sourceModelKey(state.configured!)) : undefined;
  return { state, choices, value, windowText, setWindowText, error, saving, change, saveWindow, selected };
}
