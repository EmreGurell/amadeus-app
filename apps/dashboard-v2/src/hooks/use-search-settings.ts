import { useCallback, useEffect, useRef, useState } from "react";
import { apiJson, type AccountStatus, type ModelCatalogEntry, type ModelCatalogResponse } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

export interface SourceModelSetting { account_id: string; model: string }
export interface SourceModelChoice extends SourceModelSetting { account_label: string; brand?: string }
export type SummaryModelTarget = (SourceModelSetting & { source: "configured" | "none" | "ollama" | "claude"; error?: never })
  | { source: "unavailable"; error: string; account_id?: never; model?: never };
export interface SummaryModelSelection {
  configured: SourceModelSetting | null;
  effective: SummaryModelTarget;
}
export interface EmbeddingModelSelection extends SummaryModelSelection {
  effective: SourceModelSetting & { model_key: string; source: "configured" | "none" };
  progress: { indexed: number; total: number } | null;
  last_error?: string;
}
export const SEARCH_PROGRESS_INTERVAL_MS = 5_000;
export const EMBEDDING_OFF = "__off__";
export const SUMMARY_AUTOMATIC = "__automatic__";
const EMBEDDING_PATH = "/v1/sources/embedding-model";
const SUMMARY_PATH = "/v1/sources/summary-model";

export function sourceModelKey(setting: SourceModelSetting): string {
  return JSON.stringify([setting.account_id, setting.model]);
}

export function isSummaryChatModel(model: ModelCatalogEntry): boolean {
  if (model.capabilities != null) return model.capabilities.includes("completion");
  const name = model.id.toLowerCase();
  return Boolean(name) && !name.startsWith("bge-") && !name.includes("embed")
    && !name.startsWith("nomic-") && !name.startsWith("all-minilm") && !name.startsWith("mxbai-");
}

async function summaryChoices(): Promise<SourceModelChoice[]> {
  const accounts = await apiJson<AccountStatus[]>("backend", "GET", "/accounts");
  const eligible = accounts.filter(isSummaryAccount);
  const results = await Promise.allSettled(eligible.map(async (account) => {
    const params = new URLSearchParams({ brand: account.brand, account_id: account.id });
    const catalog = await apiJson<ModelCatalogResponse>("gateway", "GET", `/v1/models?${params}`);
    return catalog.models.filter(isSummaryChatModel).map((model) => ({
      account_id: account.id, account_label: account.id, model: model.id, brand: account.brand,
    }));
  }));
  if (results.length > 0 && results.every((result) => result.status === "rejected")) {
    throw new Error(t("Özet modelleri alınamadı."));
  }
  return results.flatMap((result) => result.status === "fulfilled" ? result.value : []);
}

function isSummaryAccount(account: AccountStatus): boolean {
  if (!account.active) return false;
  if (account.brand === "ollama") return account.local === true;
  return account.brand === "claude" && (account.auth || "subscription-cli") === "subscription-cli"
    && Boolean(account.command?.trim());
}

export function saveError(error: unknown, fallback: string): string {
  // Only API messages belong in settings; transport diagnostics may contain URLs.
  if (error && typeof error === "object" && "body" in error && typeof error.body === "string") {
    try {
      const body = JSON.parse(error.body) as { error?: string; message?: string };
      if (typeof body.error === "string") return body.error;
      if (typeof body.message === "string") return body.message;
    } catch { return fallback; }
  }
  return fallback;
}

function useSearchModels() {
  const [embeddingModels, setEmbeddingModels] = useState<SourceModelChoice[] | null>(null);
  const [summaryModels, setSummaryModels] = useState<SourceModelChoice[]>([]);
  const [embeddingModelsError, setEmbeddingModelsError] = useState<string | null>(null);
  const [summaryModelsError, setSummaryModelsError] = useState<string | null>(null);
  useEffect(() => {
    let live = true;
    void Promise.allSettled([
      apiJson<SourceModelChoice[]>("gateway", "GET", `${EMBEDDING_PATH}s`), summaryChoices(),
    ]).then(([embedding, summary]) => {
      if (!live) return;
      if (embedding.status === "fulfilled") setEmbeddingModels(embedding.value);
      else setEmbeddingModelsError(t("Ollama modelleri alınamadı."));
      if (summary.status === "fulfilled") setSummaryModels(summary.value);
      else setSummaryModelsError(t("Özet modelleri alınamadı."));
    });
    return () => { live = false; };
  }, []);
  return { embeddingModels, summaryModels, embeddingModelsError, summaryModelsError };
}

function useEmbeddingState() {
  const [embedding, setEmbedding] = useState<EmbeddingModelSelection | null>(null);
  const [embeddingValue, setEmbeddingValue] = useState(EMBEDDING_OFF);
  const [embeddingError, setEmbeddingError] = useState<string | null>(null);
  const [progressError, setProgressError] = useState<string | null>(null);
  const [embeddingSaving, setEmbeddingSaving] = useState(false);
  const mounted = useRef(false);
  const revision = useRef(0);
  const saving = useRef(false);
  return { embedding, setEmbedding, embeddingValue, setEmbeddingValue, embeddingError, setEmbeddingError,
    progressError, setProgressError, embeddingSaving, setEmbeddingSaving, mounted, revision, saving };
}
type EmbeddingState = ReturnType<typeof useEmbeddingState>;

function useEmbeddingLoad({ mounted, setEmbedding, setEmbeddingValue, setEmbeddingError }: EmbeddingState) {
  useEffect(() => {
    mounted.current = true;
    let live = true;
    void apiJson<EmbeddingModelSelection>("gateway", "GET", EMBEDDING_PATH).then((next) => {
      if (!live) return;
      setEmbedding(next);
      setEmbeddingValue(next.configured ? sourceModelKey(next.configured) : EMBEDDING_OFF);
    }).catch(() => { if (live) setEmbeddingError(t("Anlam araması ayarı alınamadı.")); });
    return () => { live = false; mounted.current = false; };
  }, [mounted, setEmbedding, setEmbeddingValue, setEmbeddingError]);
}

function useEmbeddingProgress(processing: boolean, { revision, saving, setEmbedding, setProgressError }: EmbeddingState) {
  useEffect(() => {
    if (!processing) return;
    let live = true;
    let pending = false;
    const timer = window.setInterval(() => {
      if (pending || saving.current) return;
      pending = true;
      const requestRevision = revision.current;
      void apiJson<EmbeddingModelSelection>("gateway", "GET", EMBEDDING_PATH).then((next) => {
        if (live && requestRevision === revision.current) { setEmbedding(next); setProgressError(null); }
      }).catch(() => {
        if (live && requestRevision === revision.current) setProgressError(t("İndeksleme ilerlemesi alınamadı."));
      }).finally(() => { pending = false; });
    }, SEARCH_PROGRESS_INTERVAL_MS);
    return () => { live = false; window.clearInterval(timer); };
  }, [processing, revision, saving, setEmbedding, setProgressError]);
}

function useEmbeddingChange(state: EmbeddingState, models: SourceModelChoice[] | null) {
  const { embeddingValue, revision, saving, mounted, setEmbedding, setEmbeddingValue, setEmbeddingSaving, setEmbeddingError, setProgressError } = state;
  return useCallback(async (value: string) => {
    const next = models?.find((model) => sourceModelKey(model) === value);
    if (value !== EMBEDDING_OFF && !next) return;
    const previous = embeddingValue;
    revision.current += 1;
    saving.current = true;
    setEmbeddingValue(value); setEmbeddingSaving(true); setEmbeddingError(null); setProgressError(null);
    try {
      const result = await apiJson<EmbeddingModelSelection>("gateway", "PUT", EMBEDDING_PATH,
        next ? { account_id: next.account_id, model: next.model } : { account_id: "", model: "" });
      if (mounted.current) { setEmbedding(result); setEmbeddingValue(result.configured ? sourceModelKey(result.configured) : EMBEDDING_OFF); }
    } catch (error) {
      if (mounted.current) { setEmbeddingValue(previous); setEmbeddingError(saveError(error, t("Anlam araması kaydedilemedi."))); }
    } finally {
      saving.current = false;
      if (mounted.current) setEmbeddingSaving(false);
    }
  }, [models, embeddingValue, revision, saving, mounted, setEmbedding, setEmbeddingValue, setEmbeddingSaving, setEmbeddingError, setProgressError]);
}

function useSummaryState() {
  const [summary, setSummary] = useState<SummaryModelSelection | null>(null);
  const [summaryValue, setSummaryValue] = useState(SUMMARY_AUTOMATIC);
  const [summaryError, setSummaryError] = useState<string | null>(null);
  const [summarySaving, setSummarySaving] = useState(false);
  const mounted = useRef(false);
  return { summary, setSummary, summaryValue, setSummaryValue, summaryError, setSummaryError, summarySaving, setSummarySaving, mounted };
}
type SummaryState = ReturnType<typeof useSummaryState>;

function useSummaryLoad({ mounted, setSummary, setSummaryValue, setSummaryError }: SummaryState) {
  useEffect(() => {
    mounted.current = true;
    let live = true;
    void apiJson<SummaryModelSelection>("gateway", "GET", SUMMARY_PATH).then((next) => {
      if (!live) return;
      setSummary(next);
      setSummaryValue(next.configured ? sourceModelKey(next.configured) : SUMMARY_AUTOMATIC);
    }).catch(() => { if (live) setSummaryError(t("Özet modeli ayarı alınamadı.")); });
    return () => { live = false; mounted.current = false; };
  }, [mounted, setSummary, setSummaryValue, setSummaryError]);
}

function useSummaryChange(state: SummaryState, models: SourceModelChoice[]) {
  const { summaryValue, mounted, setSummary, setSummaryValue, setSummarySaving, setSummaryError } = state;
  return useCallback(async (value: string) => {
    const next = models.find((model) => sourceModelKey(model) === value);
    if (value !== SUMMARY_AUTOMATIC && !next) return;
    const previous = summaryValue;
    setSummaryValue(value); setSummarySaving(true); setSummaryError(null);
    try {
      const result = await apiJson<SummaryModelSelection>("gateway", "PUT", SUMMARY_PATH,
        next ? { account_id: next.account_id, model: next.model } : { account_id: "", model: "" });
      if (mounted.current) { setSummary(result); setSummaryValue(result.configured ? sourceModelKey(result.configured) : SUMMARY_AUTOMATIC); }
    } catch (error) {
      if (mounted.current) { setSummaryValue(previous); setSummaryError(saveError(error, t("Özet modeli kaydedilemedi."))); }
    } finally { if (mounted.current) setSummarySaving(false); }
  }, [models, summaryValue, mounted, setSummary, setSummaryValue, setSummarySaving, setSummaryError]);
}

export function useSearchSettings() {
  const models = useSearchModels();
  const embedding = useEmbeddingState();
  const summary = useSummaryState();
  useEmbeddingLoad(embedding);
  useSummaryLoad(summary);
  const processing = embedding.embedding?.effective.source === "configured"
    && (embedding.embedding.progress === null || embedding.embedding.progress.indexed < embedding.embedding.progress.total);
  useEmbeddingProgress(processing, embedding);
  const changeEmbedding = useEmbeddingChange(embedding, models.embeddingModels);
  const changeSummary = useSummaryChange(summary, models.summaryModels);
  const summaryError = summary.summary === null
    ? models.summaryModelsError ?? summary.summaryError
    : summary.summaryError ?? summary.summary.effective.error ?? models.summaryModelsError;
  return {
    embedding: embedding.embedding, summary: summary.summary, embeddingModels: models.embeddingModels, summaryModels: models.summaryModels,
    embeddingValue: embedding.embeddingValue, summaryValue: summary.summaryValue,
    embeddingError: models.embeddingModelsError ?? embedding.embeddingError ?? embedding.progressError,
    summaryError,
    embeddingSaving: embedding.embeddingSaving, summarySaving: summary.summarySaving, processing, changeEmbedding, changeSummary,
  };
}
