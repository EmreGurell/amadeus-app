import { modelNameOf, rememberedModelName, rememberModelNames } from "@/lib/model-names";
import { Fragment, useCallback, useEffect, useId, useMemo, useRef, useState, type KeyboardEvent, type ReactNode, type RefObject } from "react";
import { Check, ChevronDown, ChevronRight, RotateCcw, Search, Users, Zap } from "@/components/icons";
import { Slider } from "radix-ui";
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { ProviderLogo } from "@/components/app/settings-accounts";
import { isBridgeCliBrand, isNativeOnlyBrand, NATIVE_CHAT_LIMITS, providerBrand } from "@/lib/provider-brands";
import { splitLatestModels } from "@/lib/latest-models";
import { bodylessTargetTail } from "@/lib/session-ref";
import { onBrandCatalogStale } from "@/lib/brand-catalog-events";
import { ApiError, apiJson, onBackendReady, type AccountStatus, type Agent, type ModelCatalogResponse, type Provider } from "@/lib/api";
import { locale, t } from "@amadeus/chat-core/i18n";

const TARGET_STORAGE_KEY = "amadeus:chat-target";
const MODEL_PICKER_CHIP_MAX_WIDTH_PX = 240;
const MODEL_CATALOG_CACHE_TTL_MS = 5 * 60 * 1000;
const EFFORT_THUMB_SIZE_PX = 24;
const EFFORT_THUMB_RADIUS_PX = EFFORT_THUMB_SIZE_PX / 2;
const modelCatalogCache = new Map<string, { value: ModelCatalogResponse; expiresAt: number }>();
const modelCatalogRequests = new Map<string, Promise<ModelCatalogResponse>>();
const claudeReasoningEfforts = ["low", "medium", "high", "xhigh", "max"];
const codexDefaultReasoningEfforts = ["low", "medium", "high", "xhigh"];
const effortLabels: Record<string, string> = {
  low: "Low", minimal: "Minimal", medium: "Medium", high: "High",
  xhigh: "XHigh", max: "Max", ultra: "Ultra",
};

// Account ids are per environment: two servers may both have a "claude-1".
function modelCatalogKey(brand: string, accountId: string, env = "local"): string {
  return `${env}\u0000${brand}\u0000${accountId}`;
}

export function readModelCatalog(brand: string, accountId: string, env = "local"): ModelCatalogResponse | null {
  if (!accountId) return null;
  const key = modelCatalogKey(brand, accountId, env);
  const cached = modelCatalogCache.get(key);
  if (cached && Date.now() < cached.expiresAt) return cached.value;
  if (cached) modelCatalogCache.delete(key);
  return null;
}

// After an account's address or key changed, its old list is not its list.
export function forgetModelCatalog(brand: string, accountId: string, env = "local"): void {
  modelCatalogCache.delete(modelCatalogKey(brand, accountId, env));
}

// A brand's CLI was updated here: every cached list of that brand on this computer is out of date (a server's
// own CLI is not the one that changed).
export function forgetBrandModelCatalogs(brand: string, env = "local"): void {
  const prefix = `${modelCatalogKey(brand, "", env)}`;
  for (const key of [...modelCatalogCache.keys()]) {
    if (key.startsWith(prefix)) modelCatalogCache.delete(key);
  }
}
onBrandCatalogStale((brand) => forgetBrandModelCatalogs(brand));

function modelCatalogIsLoading(brand: string, accountId: string, env = "local"): boolean {
  return Boolean(accountId && modelCatalogRequests.has(modelCatalogKey(brand, accountId, env)));
}

// The environment whose catalogs the picker on screen reads (set by ModelPicker's
// own render, so every helper below sees the picker's environment).
let pickerEnv = "local";
export function selectPickerEnv(env: string): void { pickerEnv = env; }
const readPickerCatalog = (brand: string, accountId: string) => readModelCatalog(brand, accountId, pickerEnv);
const fetchPickerCatalog = (brand: string, accountId: string) => fetchModelCatalog(brand, accountId, pickerEnv);
const pickerCatalogLoading = (brand: string, accountId: string) => modelCatalogIsLoading(brand, accountId, pickerEnv);
const pickerCatalogKey = (brand: string, accountId: string) => modelCatalogKey(brand, accountId, pickerEnv);

function firstActiveAccountId(accounts: AccountStatus[], brand: string): string {
  return accounts.find((account) => account.brand === brand && account.active)?.id ?? "";
}

function targetAccountId(brand: string, target: ChatTarget | null, accounts: AccountStatus[]): string {
  if (target?.kind === "brand" && target.brand === brand && target.accountId) return target.accountId;
  return firstActiveAccountId(accounts, brand);
}

function hasActivePinnedAccount(target: BrandChatTarget, accounts: AccountStatus[]): boolean {
  return Boolean(target.accountId && accounts.some((account) => account.id === target.accountId
    && account.brand === target.brand && account.active));
}

export function fetchModelCatalog(brand: string, accountId: string, env = "local"): Promise<ModelCatalogResponse> {
  const cached = readModelCatalog(brand, accountId, env);
  if (cached) return Promise.resolve(cached);
  if (!accountId) return Promise.reject(new Error(`No active ${brand} account`));
  const key = modelCatalogKey(brand, accountId, env);
  const pending = modelCatalogRequests.get(key);
  if (pending) return pending;
  const params = new URLSearchParams({ brand, account_id: accountId });
  const request = apiJson<ModelCatalogResponse>("gateway", "GET", `/v1/models?${params.toString()}`, ...bodylessTargetTail(env))
    .then((result) => {
      rememberModelNames(brand, result.models);
      modelCatalogCache.set(modelCatalogKey(brand, result.account_id, env), {
        value: result,
        expiresAt: Date.now() + MODEL_CATALOG_CACHE_TTL_MS,
      });
      return result;
    })
    .finally(() => { modelCatalogRequests.delete(key); });
  modelCatalogRequests.set(key, request);
  return request;
}

export type ChatTarget =
  // effort: a native agent's (H3.6d), one of its model's own levels; never set for another agent.
  | { kind: "agent"; agent: Agent; effort?: string }
  | { kind: "brand"; brand: string; accountId?: string; model?: string; effort?: string; fast?: boolean };

export type StoredChatTarget =
  | { kind: "agent"; agentId: string; effort?: string }
  | { kind: "brand"; brand: string; accountId?: string; model?: string; effort?: string; fast?: boolean };

export type BrandChatTarget = Extract<ChatTarget, { kind: "brand" }>;
export type AgentChatTarget = Extract<ChatTarget, { kind: "agent" }>;

export function agentTarget(agent: Agent, effort?: string): AgentChatTarget {
  return { kind: "agent", agent, ...(effort ? { effort } : {}) };
}

// The account and model a native agent's chat runs on, as the gateway resolves them: the agent's pinned account, else
// the first active account of its brand; the agent's own model, else the account's (H3.1c).
export function nativeAgentRuntime(agent: Agent, accounts: AccountStatus[]): { accountId: string; model: string } {
  const accountId = agent.account_id || firstActiveAccountId(accounts, agent.brand);
  const account = accounts.find((option) => option.id === accountId);
  return { accountId, model: agent.model || account?.model || "" };
}

// The effort levels a native agent's chat may choose (H3.6d): only its model's own list from the provider, as the
// gateway's model list returns it (no fixed fallback list); [] for an agent that takes none (not native, or a model
// that lists none); null while that list is not loaded yet.
export function nativeAgentEfforts(agent: Agent, accounts: AccountStatus[], providers: readonly Provider[], env = pickerEnv): string[] | null {
  if (!isNativeOnlyBrand(agent.brand, providers)) return [];
  const { accountId, model } = nativeAgentRuntime(agent, accounts);
  if (!accountId || !model) return [];
  const catalog = readModelCatalog(agent.brand, accountId, env);
  if (!catalog) return null;
  return catalog.models.find((entry) => entry.id === model)?.reasoning_efforts ?? [];
}

// A saved effort the agent's current list does not have is dropped (the gateway would refuse the turn); one whose list
// is not loaded yet goes as it is, for the gateway to check.
export function usableAgentEffort(agent: Agent, effort: string | null | undefined, accounts: AccountStatus[],
  providers: readonly Provider[], env = pickerEnv): string | undefined {
  if (!effort) return undefined;
  const efforts = nativeAgentEfforts(agent, accounts, providers, env);
  return efforts === null || efforts.includes(effort) ? effort : undefined;
}

function nativeAgentDefaultEffort(agent: Agent, accounts: AccountStatus[]): string | undefined {
  const { accountId, model } = nativeAgentRuntime(agent, accounts);
  return readPickerCatalog(agent.brand, accountId)?.models.find((entry) => entry.id === model)?.default_reasoning_effort || undefined;
}

export function useSelectedModelCatalog(target: ChatTarget | null, accounts: AccountStatus[], env = "local",
  providers: readonly Provider[] = []): void {
  // A native agent's list too (H3.6d): its efforts come from its model's entry.
  const nativeBrand = target?.kind === "agent" && isNativeOnlyBrand(target.agent.brand, providers) ? target.agent.brand : undefined;
  const brand = target?.kind === "brand" ? target.brand : nativeBrand;
  const accountId = target?.kind === "brand" ? targetAccountId(target.brand, target, accounts)
    : target?.kind === "agent" && nativeBrand ? nativeAgentRuntime(target.agent, accounts).accountId : undefined;
  const [, setCatalogRevision] = useState(0);
  useEffect(() => {
    if (!brand || (!isBridgeCliBrand(brand) && brand !== nativeBrand)
      || !accountId || readModelCatalog(brand, accountId, env)) return;
    let active = true;
    void fetchModelCatalog(brand, accountId, env).then(() => {
      if (active) setCatalogRevision((revision) => revision + 1);
    }).catch((error: unknown) => reportCatalogFailure(t("Model kataloğu"), { status: "rejected", reason: error }));
    return () => { active = false; };
  }, [accountId, brand, env, nativeBrand]);
}

export function brandTarget(brand: string, fields: Partial<Pick<BrandChatTarget, "accountId" | "model" | "effort" | "fast">> = {}): BrandChatTarget {
  const accountId = brand === "ollama" || fields.model ? fields.accountId : undefined;
  return { kind: "brand", brand,
    ...(accountId ? { accountId } : {}),
    ...(fields.model ? { model: fields.model } : {}),
    ...(fields.effort ? { effort: fields.effort } : {}),
    ...(fields.fast !== undefined ? { fast: fields.fast } : {}) };
}

export interface ModelPickerCatalog {
  providers: Provider[];
  accounts: AccountStatus[];
  loaded: boolean;
  accountsLoaded: boolean;
  refresh: () => Promise<void>;
  refreshSnapshot?: () => Promise<ModelPickerCatalogRefresh>;
}

export interface ModelPickerCatalogRefresh {
  accounts: AccountStatus[] | null;
  current: boolean;
}

interface ModelPickerProps {
  agents: Agent[];
  catalog: ModelPickerCatalog;
  value: ChatTarget | null;
  disabled: boolean;
  onChange: (target: ChatTarget) => void;
  onOpenSettings?: () => void;
  // Automation targets must pin a full catalog id; chat keeps its current
  // default-model option through the false default.
  requireExplicitModel?: boolean;
  ariaLabel?: string;
  emptyLabel?: string;
  triggerClassName?: string;
  triggerId?: string;
  onOpenStateChange?: (open: boolean) => void;
  openPickerRequest?: number;
  // The environment whose accounts and models the catalog lists ("local", or a server id).
  env?: string;
}

function reportCatalogFailure(label: string, result: PromiseSettledResult<unknown>): void {
  if (result.status === "rejected") console.warn(`${label} yüklenemedi:`, result.reason);
}

// `env` is the environment whose accounts and models are listed ("local", or a server id).
export function useModelPickerCatalog(env = "local"): ModelPickerCatalog {
  // What was read, and for which environment: a snapshot of another environment is
  // never handed out, not even for the render in which the environment changes.
  const [snapshot, setSnapshot] = useState<{ env: string; providers: Provider[]; accounts: AccountStatus[]; loaded: boolean; accountsLoaded: boolean }>(
    { env, providers: [], accounts: [], loaded: false, accountsLoaded: false });
  const mounted = useRef(false);
  const refreshGeneration = useRef(0);
  const refreshSnapshot = useCallback(async (): Promise<ModelPickerCatalogRefresh> => {
    const generation = ++refreshGeneration.current;
    if (mounted.current) setSnapshot((current) => current.env === env ? { ...current, accountsLoaded: false } : current);
    const results = await Promise.allSettled([
      apiJson<{ providers: Provider[] }>("backend", "GET", "/accounts/providers", ...bodylessTargetTail(env)),
      apiJson<AccountStatus[]>("backend", "GET", "/accounts", ...bodylessTargetTail(env)),
    ]);
    const current = mounted.current && generation === refreshGeneration.current;
    const refreshedAccounts = results[1].status === "fulfilled" ? results[1].value : null;
    if (current) {
      const providers = results[0].status === "fulfilled" ? results[0].value.providers ?? [] : null;
      if (!providers) reportCatalogFailure(t("Sağlayıcı kataloğu"), results[0]);
      if (!refreshedAccounts) reportCatalogFailure(t("Hesaplar"), results[1]);
      setSnapshot((previous) => {
        const base = previous.env === env ? previous : { env, providers: [], accounts: [], loaded: false, accountsLoaded: false };
        return {
          ...base,
          ...(providers ? { providers, loaded: true } : {}),
          ...(refreshedAccounts ? { accounts: refreshedAccounts, accountsLoaded: true } : {}),
        };
      });
    }
    return { accounts: refreshedAccounts, current };
  }, [env]);
  const refresh = useCallback(async () => { await refreshSnapshot(); }, [refreshSnapshot]);
  useEffect(() => {
    mounted.current = true;
    let unlisten: (() => void) | undefined;
    void onBackendReady(() => { void refresh(); }).then((stop) => {
      unlisten = stop;
      if (!mounted.current) stop();
    });
    void refresh();
    return () => {
      mounted.current = false;
      refreshGeneration.current += 1;
      unlisten?.();
    };
  }, [refresh]);
  const own = snapshot.env === env ? snapshot : { providers: [], accounts: [], loaded: false, accountsLoaded: false };
  return { providers: own.providers, accounts: own.accounts, loaded: own.loaded, accountsLoaded: own.accountsLoaded, refresh, refreshSnapshot };
}

export function storedTarget(target: ChatTarget): StoredChatTarget {
  return target.kind === "agent"
    ? { kind: "agent", agentId: target.agent.id, ...(target.effort ? { effort: target.effort } : {}) }
    : brandTarget(target.brand, target);
}

export function readStoredTarget(): StoredChatTarget | null {
  try {
    const raw = window.localStorage.getItem(TARGET_STORAGE_KEY);
    if (!raw) return null;
    const value = JSON.parse(raw) as Record<string, unknown>;
    if (value.kind === "agent" && typeof value.agentId === "string") {
      return { kind: "agent", agentId: value.agentId,
        ...(typeof value.effort === "string" && value.effort ? { effort: value.effort } : {}) };
    }
    if (value.kind === "brand" && typeof value.brand === "string") {
      return brandTarget(value.brand, {
        ...(typeof value.accountId === "string" ? { accountId: value.accountId } : {}),
        ...(typeof value.model === "string" ? { model: value.model } : {}),
        ...(typeof value.effort === "string" ? { effort: value.effort } : {}),
        ...(typeof value.fast === "boolean" ? { fast: value.fast } : {}) });
    }
  } catch (error) {
    console.warn("Son sohbet hedefi okunamadı:", error);
  }
  return null;
}

export function persistStoredTarget(target: StoredChatTarget | null): void {
  try {
    if (target) window.localStorage.setItem(TARGET_STORAGE_KEY, JSON.stringify(target));
    else window.localStorage.removeItem(TARGET_STORAGE_KEY);
  } catch (error) {
    console.warn("Sohbet hedefi kaydedilemedi:", error);
  }
}

export function isTargetAvailable(target: ChatTarget, providers: Provider[], accounts: AccountStatus[]): boolean {
  if (target.kind === "agent") return !target.agent.disabled;
  const provider = providers.find((option) => option.id === target.brand && option.kind !== "coming_soon");
  if (!provider) return false;
  const active = accounts.filter((account) => account.brand === target.brand && account.active);
  if (target.accountId) {
    const pinned = active.find((account) => account.id === target.accountId);
    if (!pinned) return false;
    return target.brand !== "ollama" || pinned.model === target.model;
  }
  if (target.brand === "ollama") {
    return false;
  }
  return active.length > 0;
}

function providerTitle(provider: Provider | undefined, brand: string): string {
  if (provider) return provider.label;
  return brand.charAt(0).toLocaleUpperCase(locale()) + brand.slice(1);
}

function fallbackProvider(brand: string): Provider {
  const logoId = providerBrand(brand)?.logo_id ?? brand;
  return { id: brand, label: providerTitle(undefined, brand), unit: "", kind: "cloud_cli", logo_id: logoId };
}

function modelLabel(target: ChatTarget, providers: Provider[], accounts: AccountStatus[]): string {
  if (target.kind === "agent") return target.agent.name;
  const provider = providers.find((option) => option.id === target.brand);
  let name = providerTitle(provider, target.brand);
  const accountId = targetAccountId(target.brand, target, accounts);
  const models = readPickerCatalog(target.brand, accountId)?.models ?? [];
  if (target.model) {
    name = models.find((model) => model.id === target.model)?.label ?? modelNameOf(target.brand, target.model);
  } else {
    name = models.find((model) => model.id === "default")?.label ?? rememberedModelName(target.brand, "default") ?? name;
  }
  return name;
}

// Case-insensitive for both Turkish and English casing rules (so "ID" and "id", "Istanbul" and "İstanbul" both match).
export function matchesQuery(values: string[], query: string): boolean {
  const needle = query.trim();
  if (!needle) return true;
  return ["tr-TR", "en-US"].some((locale) => {
    const lowered = needle.toLocaleLowerCase(locale);
    return values.some((value) => value.toLocaleLowerCase(locale).includes(lowered));
  });
}

function defaultTargetCapabilities(brand: string, accountId: string): { efforts: string[]; fastSupported: boolean } {
  const catalog = readPickerCatalog(brand, accountId);
  if (!catalog) {
    const efforts = brand === "claude" ? claudeReasoningEfforts
      : brand === "codex" ? codexDefaultReasoningEfforts : [];
    return { efforts, fastSupported: false };
  }
  const models = catalog.models;
  // The CLI chooses its configured default independently, so only shared model capabilities are safe.
  const efforts = models[0]?.reasoning_efforts?.filter((effort) =>
    models.every((entry) => entry.reasoning_efforts?.includes(effort))) ?? [];
  return {
    efforts,
    fastSupported: models.length > 0 && models.every((entry) => entry.fast_supported),
  };
}

function effortsFor(brand: string, accountId: string, model?: string): string[] {
  if (!model) return defaultTargetCapabilities(brand, accountId).efforts;
  const models = readPickerCatalog(brand, accountId)?.models ?? [];
  const selected = models.find((entry) => entry.id === model);
  if (selected?.reasoning_efforts?.length) return selected.reasoning_efforts;
  if (brand === "claude") return claudeReasoningEfforts;
  return [];
}

function defaultReasoningEffort(brand: string, accountId: string, model?: string): string | undefined {
  if (brand !== "codex" && brand !== "antigravity") return undefined;
  const models = readPickerCatalog(brand, accountId)?.models ?? [];
  const selected = model ? models.find((entry) => entry.id === model) : models.find((entry) => entry.id === "default");
  return selected?.default_reasoning_effort;
}

function fastModeInfo(brand: string, accountId: string, model?: string): { supported: boolean; description: string } {
  if (brand === "claude") return { supported: true, description: t("Ek kullanım gerektirir") };
  if (brand !== "codex") return { supported: false, description: "" };
  if (!model) return { supported: defaultTargetCapabilities(brand, accountId).fastSupported, description: "" };
  const models = readPickerCatalog(brand, accountId)?.models ?? [];
  const selected = models.find((entry) => entry.id === model);
  return { supported: selected?.fast_supported ?? false, description: selected?.fast_description ?? "" };
}

export function reasoningEffortTitle(effort: string): string {
  return effortLabels[effort] ?? effort.charAt(0).toLocaleUpperCase("en-US") + effort.slice(1);
}

const effortTitle = reasoningEffortTitle;

function hasEffortOptions(target: ChatTarget | null): target is BrandChatTarget {
  return target?.kind === "brand" && isBridgeCliBrand(target.brand);
}

export function reasoningEffortsForTarget(target: ChatTarget | null, accounts: AccountStatus[], providers: readonly Provider[] = []): string[] {
  if (target?.kind === "agent") return nativeAgentEfforts(target.agent, accounts, providers) ?? [];
  if (!hasEffortOptions(target)) return [];
  return effortsFor(target.brand, targetAccountId(target.brand, target, accounts), target.model);
}

export function supportsFastMode(target: ChatTarget | null, accounts: AccountStatus[]): boolean {
  if (target?.kind !== "brand") return false;
  return fastModeInfo(target.brand, targetAccountId(target.brand, target, accounts), target.model).supported;
}

export function targetChipLabel(target: ChatTarget | null, providers: Provider[], accounts: AccountStatus[]): string {
  if (!target) return t("Bot seç");
  const label = modelLabel(target, providers, accounts);
  if (target.kind !== "brand") return `${label}${target.effort ? ` · ${effortTitle(target.effort)}` : ""}`;
  return `${label}${target.effort ? ` · ${effortTitle(target.effort)}` : ""}${target.fast ? " · Fast" : ""}`;
}


function useEffortOptions(target: BrandChatTarget, accountId: string, open: boolean,
  onSelect: (target: ChatTarget) => void, onCatalogLoaded: () => void) {
  useEffect(() => {
    if (!open || !accountId || readPickerCatalog(target.brand, accountId)) return;
    let active = true;
    void fetchPickerCatalog(target.brand, accountId).then(() => {
      if (active) onCatalogLoaded();
    }).catch((error: unknown) => reportCatalogFailure(t("Model kataloğu"), { status: "rejected", reason: error }));
    return () => { active = false; };
  }, [accountId, onCatalogLoaded, open, target.brand]);

  const efforts = effortsFor(target.brand, accountId, target.model);
  const defaultEffort = defaultReasoningEffort(target.brand, accountId, target.model);
  const stops: (string | undefined)[] = [undefined, ...efforts];
  const selectedIndex = target.effort ? Math.max(0, stops.indexOf(target.effort)) : 0;
  const fastInfo = fastModeInfo(target.brand, accountId, target.model);
  const hasCatalog = Boolean(readPickerCatalog(target.brand, accountId));
  const effortKey = efforts.join("\u0000");
  const currentLevel = target.effort ? effortTitle(target.effort)
    : defaultEffort ? t("Varsayılan ({defaultEffort})", { defaultEffort }) : t("Varsayılan");
  useEffect(() => {
    if (!hasCatalog) return;
    if (target.effort && !efforts.includes(target.effort)) {
      onSelect(brandTarget(target.brand, { ...target, effort: undefined }));
      return;
    }
    if (target.fast && !fastInfo.supported) {
      onSelect(brandTarget(target.brand, { ...target, fast: false }));
    }
  }, [effortKey, fastInfo.supported, hasCatalog, onSelect, target]);
  return { stops, selectedIndex, currentLevel, fastSupported: fastInfo.supported };
}

function EffortHeader({ target, modelName, currentLevel, fastSupported, disabled, onSelect, onOpenPicker }: {
  target: BrandChatTarget; modelName: string; currentLevel: string; fastSupported: boolean;
  disabled: boolean; onSelect: (target: ChatTarget) => void; onOpenPicker: () => void;
}) {
  return <div className="mb-3 flex items-center gap-2">
    <button type="button" title={t("Fast")} aria-label={t("Fast")} aria-pressed={Boolean(target.fast)}
      disabled={disabled || !fastSupported}
      onClick={() => onSelect(brandTarget(target.brand, { ...target, fast: !target.fast }))}
      className={`flex h-8 shrink-0 items-center justify-center gap-1.5 rounded-lg border px-2 text-xs transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring ${target.fast
        ? "border-primary bg-primary text-primary-foreground"
        : "border-picker-border bg-surface text-muted-foreground hover:bg-picker-chip hover:text-foreground"} disabled:cursor-not-allowed disabled:opacity-40`}>
      <Zap aria-hidden="true" className="size-4" /><span>{t("Fast")}</span>
    </button>
    <button type="button" aria-label={t("Model seç: {modelName}", { modelName })} title={t("Model veya bot seç")}
      disabled={disabled} onClick={onOpenPicker}
      className="min-w-0 flex-1 rounded-md text-center focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-default">
      <div className="flex items-center justify-center gap-0.5">
        <span className="truncate text-[13px] font-medium leading-4">{currentLevel}</span>
        <ChevronRight aria-hidden="true" className="size-3 shrink-0 text-text-dim" />
      </div>
      <span className="block truncate text-[12px] leading-4 text-muted-foreground">{modelName}</span>
    </button>
    <button type="button" aria-label={t("Efor ve Fast ayarlarını sıfırla")} disabled={disabled}
      onClick={() => onSelect(brandTarget(target.brand, { ...target, effort: undefined, fast: false }))}
      className="flex size-8 shrink-0 items-center justify-center rounded-lg border border-transparent text-text-dim transition-colors hover:border-picker-border hover:bg-surface hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-default disabled:opacity-40">
      <RotateCcw aria-hidden="true" className="size-4" />
    </button>
  </div>;
}

function EffortSlider({ stops, selectedIndex, currentLevel, disabled, onChange }: {
  stops: (string | undefined)[]; selectedIndex: number; currentLevel: string; disabled: boolean;
  onChange: (index: number) => void;
}) {
  return <Slider.Root dir="ltr" value={[selectedIndex]} min={0} max={Math.max(0, stops.length - 1)} step={1}
    onValueChange={(values) => onChange(values[0] ?? 0)} aria-label={t("Efor düzeyi")}
    disabled={disabled || stops.length < 2}
    onKeyDown={(event) => {
      if (["ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown", "Home", "End", "PageUp", "PageDown"].includes(event.key)) {
        event.stopPropagation();
      }
    }}
    className="relative flex h-7 w-full touch-none items-center select-none">
    <Slider.Track className="relative h-7 w-full rounded-full border border-picker-border bg-surface" />
    {stops.map((stop, index) => <span key={stop ?? "default"} aria-hidden="true"
      style={{ left: `calc(${EFFORT_THUMB_RADIUS_PX}px + (100% - ${EFFORT_THUMB_SIZE_PX}px) * ${stops.length < 2 ? 0 : index / (stops.length - 1)})` }}
      className="absolute top-1/2 z-10 size-1 -translate-x-1/2 -translate-y-1/2 rounded-full bg-muted-foreground/60" />)}
    <Slider.Thumb aria-label={t("Efor düzeyi")} aria-valuetext={currentLevel}
      style={{ width: EFFORT_THUMB_SIZE_PX, height: EFFORT_THUMB_SIZE_PX }}
      className="z-20 block rounded-full border border-picker-border bg-primary shadow-md outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50" />
  </Slider.Root>;
}

function EffortCard({ target, accountId, modelName, disabled, onSelect, onCatalogLoaded, onOpenPicker, onEscape }: {
  target: BrandChatTarget;
  accountId: string;
  modelName: string;
  disabled: boolean;
  onSelect: (target: ChatTarget) => void; onCatalogLoaded: () => void;
  onOpenPicker: () => void; onEscape: () => void;
}) {
  const { stops, selectedIndex, currentLevel, fastSupported } = useEffortOptions(
    target, accountId, true, onSelect, onCatalogLoaded);
  const chooseEffort = (index: number) => onSelect(brandTarget(target.brand, {
    ...target, effort: stops[Math.min(Math.max(index, 0), stops.length - 1)],
  }));
  return <DropdownMenuContent align="end" side="top" sideOffset={8} style={{ direction: "ltr" }}
    onEscapeKeyDown={(event) => { event.preventDefault(); onEscape(); }}
    className="w-[270px] rounded-2xl border border-picker-border bg-surface-raised p-3 text-foreground shadow-xl">
    <EffortHeader target={target} modelName={modelName} currentLevel={currentLevel}
      fastSupported={fastSupported} disabled={disabled} onSelect={onSelect} onOpenPicker={onOpenPicker} />
    <EffortSlider stops={stops} selectedIndex={selectedIndex} currentLevel={currentLevel}
      disabled={disabled} onChange={chooseEffort} />
  </DropdownMenuContent>;
}

// A native agent's levels (H3.6d), only from its model's own list. No Fast: these providers have none.
function agentHasEffortOptions(target: ChatTarget | null, accounts: AccountStatus[], providers: readonly Provider[]): target is AgentChatTarget {
  return target?.kind === "agent" && (nativeAgentEfforts(target.agent, accounts, providers)?.length ?? 0) > 0;
}

function AgentEffortCard({ target, accounts, providers, disabled, onSelect, onOpenPicker, onEscape }: {
  target: AgentChatTarget; accounts: AccountStatus[]; providers: readonly Provider[]; disabled: boolean;
  onSelect: (target: ChatTarget) => void; onOpenPicker: () => void; onEscape: () => void;
}) {
  const efforts = nativeAgentEfforts(target.agent, accounts, providers) ?? [];
  const stops: (string | undefined)[] = [undefined, ...efforts];
  const selectedIndex = target.effort ? Math.max(0, stops.indexOf(target.effort)) : 0;
  const defaultEffort = nativeAgentDefaultEffort(target.agent, accounts);
  const currentLevel = target.effort ? effortTitle(target.effort)
    : defaultEffort ? t("Varsayılan ({defaultEffort})", { defaultEffort }) : t("Varsayılan");
  const { accountId, model } = nativeAgentRuntime(target.agent, accounts);
  const modelName = readPickerCatalog(target.agent.brand, accountId)?.models.find((entry) => entry.id === model)?.label ?? model;
  return <DropdownMenuContent align="end" side="top" sideOffset={8} style={{ direction: "ltr" }}
    onEscapeKeyDown={(event) => { event.preventDefault(); onEscape(); }}
    className="w-[270px] rounded-2xl border border-picker-border bg-surface-raised p-3 text-foreground shadow-xl">
    <div className="mb-3 flex items-center gap-2">
      <button type="button" aria-label={t("Bot seç: {agentName}", { agentName: target.agent.name })} title={t("Model veya bot seç")}
        disabled={disabled} onClick={onOpenPicker}
        className="min-w-0 flex-1 rounded-md text-center focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-default">
        <div className="flex items-center justify-center gap-0.5">
          <span className="truncate text-[13px] font-medium leading-4">{currentLevel}</span>
          <ChevronRight aria-hidden="true" className="size-3 shrink-0 text-text-dim" />
        </div>
        <span className="block truncate text-[12px] leading-4 text-muted-foreground">{target.agent.name} · {modelName}</span>
      </button>
      <button type="button" aria-label={t("Efor ayarını sıfırla")} disabled={disabled}
        onClick={() => onSelect(agentTarget(target.agent))}
        className="flex size-8 shrink-0 items-center justify-center rounded-lg border border-transparent text-text-dim transition-colors hover:border-picker-border hover:bg-surface hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-default disabled:opacity-40">
        <RotateCcw aria-hidden="true" className="size-4" />
      </button>
    </div>
    <EffortSlider stops={stops} selectedIndex={selectedIndex} currentLevel={currentLevel} disabled={disabled}
      onChange={(index) => onSelect(agentTarget(target.agent, stops[Math.min(Math.max(index, 0), stops.length - 1)]))} />
  </DropdownMenuContent>;
}

export const AGENTS_TAB = "agents";

type PickerRow = {
  key: string; label: string; meta?: string; metaWarning?: boolean; selected: boolean;
  search: string[]; leading?: ReactNode; pick: () => void;
  // Listed but not choosable here, and why.
  unavailable?: string;
  // Shown on hover of a row that can be chosen.
  hint?: string;
  // The heading this row sits under in the unfiltered list.
  group?: string;
};

const LATEST_GROUP = t("En güncel");
const OTHER_GROUP = t("Diğer modeller");

export function pickerProviders(providers: Provider[], requireExplicitModel: boolean): Provider[] {
  const order = ["claude", "codex", "antigravity", "ollama"];
  const rank = (provider: Provider) => order.includes(provider.id) ? order.indexOf(provider.id) : order.length;
  return providers
    .filter((provider) => (provider.kind === "cloud_cli" || provider.kind === "local")
      && (!requireExplicitModel || order.includes(provider.id)))
    .sort((a, b) => rank(a) - rank(b));
}

// Agents tab unless the current selection is a brand whose tab is usable.
export function initialPickerTab(value: ChatTarget | null, usableProviderIds: string[]): string {
  return value?.kind === "brand" && usableProviderIds.includes(value.brand) ? value.brand : AGENTS_TAB;
}

export function filterPickerRows<T extends { label: string; search?: string[] }>(rows: T[], query: string): T[] {
  const needle = query.trim();
  return needle ? rows.filter((row) => matchesQuery([row.label, ...(row.search ?? [])], needle)) : rows;
}

function useBrandCatalog(brand: string, accountId: string, enabled: boolean, onLoaded: () => void) {
  const [loadingKey, setLoadingKey] = useState("");
  const [loadError, setLoadError] = useState<{ key: string; status: number } | null>(null);
  const key = pickerCatalogKey(brand, accountId);
  const catalog = readPickerCatalog(brand, accountId);
  const load = useCallback(async () => {
    setLoadingKey(key);
    setLoadError(null);
    try {
      await fetchPickerCatalog(brand, accountId);
      onLoaded();
    } catch (error) {
      setLoadError({ key, status: error instanceof ApiError ? error.status : 0 });
    } finally {
      setLoadingKey((current) => current === key ? "" : current);
    }
  }, [accountId, brand, key, onLoaded]);
  useEffect(() => {
    if (enabled && accountId && !catalog && loadError?.key !== key && loadingKey !== key
      && !pickerCatalogLoading(brand, accountId)) void load();
  }, [accountId, brand, catalog, enabled, key, load, loadError, loadingKey]);
  return {
    catalog,
    loading: enabled && !catalog && (loadingKey === key || pickerCatalogLoading(brand, accountId)),
    errorStatus: loadError?.key === key ? loadError.status : null,
    reload: () => void load(),
  };
}

function PickerTabButton({ id, panelId, selected, disabled, label, hint, icon, onSelect, onKeyDown }: {
  id: string; panelId: string; selected: boolean; disabled?: boolean; label: string; hint?: string;
  icon: ReactNode; onSelect: () => void; onKeyDown: (event: KeyboardEvent<HTMLButtonElement>) => void;
}) {
  return <button type="button" role="tab" id={id} aria-controls={panelId} aria-selected={selected} aria-disabled={disabled || undefined}
    tabIndex={selected ? 0 : -1} data-picker-tab="" onFocus={(event) => event.currentTarget.scrollIntoView?.({ block: "nearest" })} title={hint ? `${label} · ${hint}` : label}
    onClick={() => { if (!disabled) onSelect(); }} onKeyDown={onKeyDown}
    className={`flex h-8 w-full items-center gap-2 rounded-md px-2 text-left text-[13px] transition-colors focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring ${selected
      ? "bg-picker-chip/60 font-medium text-foreground" : "text-muted-foreground hover:text-foreground"} ${disabled ? "cursor-default opacity-45 hover:text-muted-foreground" : ""}`}>
    <span className="flex size-4 shrink-0 items-center justify-center">{icon}</span>
    <span className="min-w-0 flex-1 truncate">{label}</span>
    {hint && <span className="shrink-0 text-[11px] text-warning">{hint}</span>}
  </button>;
}

function PickerOption({ row, tabbable }: { row: PickerRow; tabbable: boolean }) {
  return <button type="button" role="option" aria-selected={row.selected} data-picker-option="" aria-disabled={row.unavailable ? true : undefined}
    tabIndex={tabbable ? 0 : -1} title={row.unavailable ?? row.hint} onClick={() => { if (!row.unavailable) row.pick(); }}
    onFocus={(event) => event.currentTarget.scrollIntoView?.({ block: "nearest" })}
    className="flex h-8 w-full items-center gap-2 rounded-md px-2 text-left text-[13px] text-foreground transition-colors hover:bg-picker-chip/40 focus-visible:bg-picker-selected focus-visible:outline-none aria-disabled:cursor-default aria-disabled:opacity-45">
    {row.leading}
    <span className="min-w-0 flex-1 truncate font-medium">{row.label}</span>
    {row.selected && <Check aria-label={t("Seçili")} className="size-[14px] shrink-0 text-success" />}
    {row.meta && <span className={`max-w-[132px] shrink-0 truncate text-[12px] ${row.metaWarning ? "text-warning" : "text-text-dim"}`}>{row.meta}</span>}
  </button>;
}

function focusWithin(root: HTMLElement | null, selector: string, mode: "first" | "last"): void {
  const nodes = Array.from(root?.querySelectorAll<HTMLElement>(selector) ?? []);
  (mode === "first" ? nodes[0] : nodes.at(-1))?.focus();
}

export function ModelPickerPanel({ agents, catalog, value, requireExplicitModel, searchRef, onSelect, onOpenSettings, onCatalogLoaded }: {
  agents: Agent[]; catalog: Pick<ModelPickerCatalog, "providers" | "accounts">; value: ChatTarget | null;
  requireExplicitModel: boolean; searchRef: RefObject<HTMLInputElement | null>;
  onSelect: (target: ChatTarget) => void; onOpenSettings?: () => void; onCatalogLoaded: () => void;
}) {
  const baseId = useId();
  const providers = useMemo(() => pickerProviders(catalog.providers, requireExplicitModel), [catalog.providers, requireExplicitModel]);
  const usable = (provider: Provider) => catalog.accounts.some((account) => account.brand === provider.id && account.active)
    || (provider.id === "ollama" && !catalog.accounts.some((account) => account.brand === "ollama"));
  const [tab, setTab] = useState(() => initialPickerTab(value, providers.filter(usable).map((provider) => provider.id)));
  const [query, setQuery] = useState("");
  const listRef = useRef<HTMLDivElement>(null);
  const tabsRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    // Radix focuses the menu surface after mount; take focus back for the search field.
    searchRef.current?.focus();
    const frame = requestAnimationFrame(() => searchRef.current?.focus());
    return () => cancelAnimationFrame(frame);
  }, [searchRef]);

  const provider = providers.find((item) => item.id === tab);
  const accountId = provider ? targetAccountId(provider.id, value, catalog.accounts) : "";
  const modelBrand = isBridgeCliBrand(provider?.id);
  const brandCatalog = useBrandCatalog(provider?.id ?? "", accountId, Boolean(modelBrand), onCatalogLoaded);

  const rows = useMemo((): PickerRow[] => {
    if (tab === AGENTS_TAB) {
      const enabled = agents.filter((agent) => !agent.disabled);
      // Every enabled agent can run a chat; one whose provider has no CLI runs it on the gateway's native loop
      // (H3.1f), with fewer composer controls (see chat-screen).
      const defaultId = enabled[0]?.id;
      return enabled.map((agent) => ({
        key: agent.id, label: agent.name, search: [agent.brand], leading: <AgentAvatar agent={agent} size={24} />,
        meta: `${agent.id === defaultId ? t("varsayılan · ") : ""}${agent.brand}`,
        ...(!requireExplicitModel && isNativeOnlyBrand(agent.brand, catalog.providers) ? { hint: NATIVE_CHAT_LIMITS } : {}),
        selected: value?.kind === "agent" && value.agent.id === agent.id,
        // The same agent keeps its effort while its model still lists it; another starts without one.
        pick: () => onSelect(agentTarget(agent, value?.kind === "agent" && value.agent.id === agent.id
          ? usableAgentEffort(agent, value.effort, catalog.accounts, catalog.providers) : undefined)),
      }));
    }
    if (!provider) return [];
    const selectedBrand = value?.kind === "brand" && value.brand === provider.id;
    const selectedModel = selectedBrand ? value.model ?? "" : null;
    if (modelBrand) {
      const choose = (model?: string, catalogAccountId?: string) => {
        const pinnedAccountId = model ? catalogAccountId ?? accountId : undefined;
        const previousEffort = selectedBrand ? value.effort : undefined;
        const previousFast = selectedBrand && value.fast === true;
        const effort = previousEffort && effortsFor(provider.id, pinnedAccountId ?? accountId, model).includes(previousEffort)
          ? previousEffort : undefined;
        const fast = previousFast && fastModeInfo(provider.id, pinnedAccountId ?? accountId, model).supported;
        onSelect(brandTarget(provider.id, { accountId: pinnedAccountId, model, effort, fast }));
      };
      const list: PickerRow[] = requireExplicitModel ? [] : [{
        key: "__default", label: t("Varsayılan"), search: [], selected: selectedModel === "", pick: () => choose(),
      }];
      // The catalog's own "default" entry is the Varsayılan row above.
      const { latest, rest } = splitLatestModels((brandCatalog.catalog?.models ?? []).filter((model) => requireExplicitModel || model.id !== "default"));
      const grouped = latest.length > 0 && rest.length > 0;
      const modelRow = (model: (typeof latest)[number], group: string): PickerRow => ({
        key: model.id, label: model.label, search: [model.id], selected: selectedModel === model.id,
        ...(grouped ? { group } : {}), pick: () => choose(model.id, brandCatalog.catalog?.account_id) });
      for (const model of latest) list.push(modelRow(model, LATEST_GROUP));
      for (const model of rest) list.push(modelRow(model, OTHER_GROUP));
      return list;
    }
    if (provider.id === "ollama") {
      return catalog.accounts.filter((account) => account.brand === "ollama" && account.active && Boolean(account.model))
        .map((account) => ({
          key: account.id, label: account.model ?? "", search: [], selected: selectedBrand && value.accountId === account.id,
          meta: account.in_cooldown ? t("Limitte") : undefined, metaWarning: true,
          pick: () => onSelect(brandTarget(provider.id, { accountId: account.id, model: account.model ?? undefined })),
        }));
    }
    return [{ key: provider.id, label: provider.label, search: [provider.id], selected: selectedBrand,
      pick: () => onSelect(brandTarget(provider.id)) }];
  }, [accountId, agents, brandCatalog.catalog, catalog.accounts, catalog.providers, modelBrand, onSelect, provider, requireExplicitModel, tab, value]);

  const visible = filterPickerRows(rows, query);
  useEffect(() => {
    // Bring the selected row (and active tab) into view on open and on tab change.
    listRef.current?.querySelector<HTMLElement>('[data-picker-option][aria-selected="true"]')?.scrollIntoView?.({ block: "nearest" });
    tabsRef.current?.querySelector<HTMLElement>('[role="tab"][aria-selected="true"]')?.scrollIntoView?.({ block: "nearest" });
  }, [tab, brandCatalog.catalog]);
  const tabbableIndex = Math.max(0, visible.findIndex((row) => row.selected));
  const tabIds = [...providers.map((item) => item.id), AGENTS_TAB];
  const tabId = (id: string) => `${baseId}-tab-${id}`;
  const panelId = `${baseId}-panel`;

  const onTabKeyDown = (event: KeyboardEvent<HTMLButtonElement>, id: string) => {
    const enabled = tabIds.filter((candidate) => candidate === AGENTS_TAB
      || providers.some((item) => item.id === candidate && usable(item)));
    const index = enabled.indexOf(id);
    const move = (next: number) => {
      const target = enabled[(next + enabled.length) % enabled.length];
      setTab(target);
      requestAnimationFrame(() => document.getElementById(tabId(target))?.focus());
    };
    if (event.key === "ArrowDown") { event.preventDefault(); move(index + 1); }
    else if (event.key === "ArrowUp") { event.preventDefault(); move(index - 1); }
    else if (event.key === "Home") { event.preventDefault(); move(0); }
    else if (event.key === "End") { event.preventDefault(); move(enabled.length - 1); }
    else if (event.key === "ArrowRight") { event.preventDefault(); focusWithin(listRef.current, "[data-picker-option]", "first"); }
  };

  const onListKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    const options = Array.from(listRef.current?.querySelectorAll<HTMLElement>("[data-picker-option]") ?? []);
    const index = options.indexOf(document.activeElement as HTMLElement);
    if (event.key === "ArrowDown") { event.preventDefault(); options[Math.min(index + 1, options.length - 1)]?.focus(); }
    else if (event.key === "ArrowUp") { event.preventDefault(); if (index <= 0) searchRef.current?.focus(); else options[index - 1]?.focus(); }
    else if (event.key === "Home") { event.preventDefault(); options[0]?.focus(); }
    else if (event.key === "End") { event.preventDefault(); options.at(-1)?.focus(); }
    else if (event.key === "ArrowLeft") { event.preventDefault(); document.getElementById(tabId(tab))?.focus(); }
  };

  const state = brandCatalog.loading ? <p className="px-2 py-2 text-xs text-text-dim">{t("Modeller yükleniyor…")}</p>
    : brandCatalog.errorStatus !== null ? <div className="px-2 py-2 text-xs text-text-dim">
      <p>{brandCatalog.errorStatus === 409 ? (onOpenSettings ? t("Hesabın oturumu düşmüş — Ayarlar > Sağlayıcılar'dan yeniden giriş yap") : t("Seçilen ortamda hesap oturumu geçersiz.")) : t("Model listesi alınamadı.")}</p>
      {brandCatalog.errorStatus === 409 && onOpenSettings && <button type="button" className="mt-2 block text-left text-foreground underline" onClick={onOpenSettings}>{t("Sağlayıcı ayarlarını aç")}</button>}
      <button type="button" className="mt-2 text-left text-foreground underline" onClick={brandCatalog.reload}>{t("Tekrar dene")}</button>
    </div>
    : tab === "ollama" && !rows.length ? (onOpenSettings ? <button type="button" className="w-full rounded-md px-2 py-2 text-left text-xs text-text-dim hover:text-foreground" onClick={onOpenSettings}>
      {t("Ayarlar > Sağlayıcılar'dan model ekle")}
    </button> : <p className="px-2 py-2 text-xs text-text-dim">{t("Seçilen ortamda model yok.")}</p>)
    : !rows.length && tab === AGENTS_TAB ? <p className="px-2 py-2 text-xs text-text-dim">{t("Henüz açık bir bot yok.")}</p>
    : !visible.length ? <p role="status" className="px-2 py-6 text-center text-xs text-text-dim">{t("Sonuç yok")}</p> : null;

  return <div className="flex flex-col gap-1.5" onKeyDown={(event) => event.stopPropagation()}>
    <div className="flex h-[30px] shrink-0 items-center gap-2 rounded-lg border border-panel-border bg-picker-input px-2">
      <Search aria-hidden="true" className="size-[14px] shrink-0 text-text-dim" />
      <input ref={searchRef} aria-label={t("Bot veya model ara")} autoComplete="off" autoFocus
        className="min-w-0 flex-1 bg-transparent text-xs text-foreground outline-none placeholder:text-text-dim"
        placeholder={t("Bot veya model ara…")} value={query} onChange={(event) => setQuery(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === "ArrowDown") { event.preventDefault(); focusWithin(listRef.current, "[data-picker-option]", "first"); }
          else if (event.key === "ArrowUp") { event.preventDefault(); focusWithin(listRef.current, "[data-picker-option]", "last"); }
          else if (event.key === "Enter") { event.preventDefault(); visible.find((row) => !row.unavailable)?.pick(); }
        }} />
    </div>
    <div className="flex h-[min(292px,calc(100vh-96px))] shrink-0 gap-1.5">
      <div ref={tabsRef} role="tablist" aria-orientation="vertical" aria-label={t("Kaynak")}
        className="flex w-[116px] shrink-0 flex-col gap-0.5 overflow-y-auto border-r border-picker-border pr-1.5">
        {providers.map((item) => {
          const linked = catalog.accounts.filter((account) => account.brand === item.id);
          const active = linked.filter((account) => account.active);
          const cooling = active.length > 0 && active.every((account) => account.in_cooldown);
          const disabled = !usable(item);
          return <PickerTabButton key={item.id} id={tabId(item.id)} panelId={panelId} selected={tab === item.id}
            disabled={disabled} label={providerTitle(item, item.id)} hint={cooling ? t("Limitte") : undefined}
            icon={<ProviderLogo provider={item} size={16} />} onSelect={() => setTab(item.id)}
            onKeyDown={(event) => onTabKeyDown(event, item.id)} />;
        })}
        <PickerTabButton id={tabId(AGENTS_TAB)} panelId={panelId} selected={tab === AGENTS_TAB} label={t("Botlar")}
          icon={<Users aria-hidden="true" className="size-4" />} onSelect={() => setTab(AGENTS_TAB)}
          onKeyDown={(event) => onTabKeyDown(event, AGENTS_TAB)} />
      </div>
      <div role="tabpanel" id={panelId} aria-labelledby={tabId(tab)} className="min-h-0 min-w-0 flex-1 overflow-y-auto">
        <div ref={listRef} role="listbox" aria-label={tab === AGENTS_TAB ? t("Botlar") : t("Modeller")} onKeyDown={onListKeyDown} className="flex flex-col gap-0.5">
          {state ?? visible.map((row, index) => <Fragment key={row.key}>
            {!query.trim() && row.group && row.group !== visible[index - 1]?.group
              && <div role="presentation" className="px-2 pt-2 pb-1 text-[12px] font-medium text-text-dim">{row.group}</div>}
            <PickerOption row={row} tabbable={index === tabbableIndex} />
          </Fragment>)}
        </div>
      </div>
    </div>
  </div>;
}

function PickerMenu({ agents, catalog, value, requireExplicitModel, searchRef, onSelect, onOpenSettings, onCatalogLoaded, onEscape }: {
  agents: Agent[]; catalog: ModelPickerCatalog; value: ChatTarget | null;
  requireExplicitModel: boolean;
  searchRef: RefObject<HTMLInputElement | null>;
  onSelect: (target: ChatTarget) => void;
  onOpenSettings?: () => void; onCatalogLoaded: () => void;
  onEscape: () => void;
}) {
  return <DropdownMenuContent align="end" side="top" sideOffset={8} collisionPadding={12} style={{ direction: "ltr" }}
    role="dialog" aria-label={t("Bot veya model seç")}
    onEscapeKeyDown={(event) => { event.preventDefault(); onEscape(); }}
    className="flex w-[min(520px,calc(100vw-24px))] max-w-none flex-col overflow-hidden rounded-xl border border-picker-border bg-surface-raised p-1.5 text-foreground shadow-xl">
    <ModelPickerPanel agents={agents} catalog={catalog} value={value} requireExplicitModel={requireExplicitModel}
      searchRef={searchRef} onSelect={onSelect} onOpenSettings={onOpenSettings} onCatalogLoaded={onCatalogLoaded} />
  </DropdownMenuContent>;
}

export function ModelPicker({ agents, catalog, value, disabled, onChange, onOpenSettings, requireExplicitModel = false, ariaLabel, emptyLabel, triggerClassName, triggerId, onOpenStateChange, openPickerRequest, env = "local" }: ModelPickerProps) {
  pickerEnv = env;
  const [view, setView] = useState<"closed" | "picker" | "effort">("closed");
  const [, setCatalogRevision] = useState(0);
  const searchRef = useRef<HTMLInputElement>(null);
  const lastOpenPickerRequest = useRef(openPickerRequest);
  const open = view !== "closed";
  const onCatalogLoaded = useCallback(() => setCatalogRevision((revision) => revision + 1), []);
  useEffect(() => { onOpenStateChange?.(open); }, [onOpenStateChange, open]);
  useEffect(() => {
    if (openPickerRequest === undefined || openPickerRequest === lastOpenPickerRequest.current) return;
    lastOpenPickerRequest.current = openPickerRequest;
    if (disabled) return;
    setView("picker");
    void catalog.refresh();
  }, [catalog.refresh, disabled, openPickerRequest]);
  const selectedProvider = useMemo(() => value?.kind === "brand"
    ? catalog.providers.find((provider) => provider.id === value.brand) ?? fallbackProvider(value.brand) : null,
  [catalog.providers, value]);
  const pinnedAccountUnavailable = catalog.loaded && value?.kind === "brand" && Boolean(value.accountId)
    && !hasActivePinnedAccount(value, catalog.accounts);
  const label = pinnedAccountUnavailable ? t("Hesap kullanılamıyor")
    : value ? targetChipLabel(value, catalog.providers, catalog.accounts) : emptyLabel ?? t("Bot seç");
  const showsEfforts = (target: ChatTarget | null) => hasEffortOptions(target)
    || agentHasEffortOptions(target, catalog.accounts, catalog.providers);
  const choose = (target: ChatTarget) => {
    onChange(target);
    setView(showsEfforts(target) ? "effort" : "closed");
  };
  // A native agent's saved effort its model no longer lists is dropped (H3.6d), as a brand's is (useEffortOptions).
  const staleAgentEffort = !disabled && value?.kind === "agent" && Boolean(value.effort)
    && usableAgentEffort(value.agent, value.effort, catalog.accounts, catalog.providers) === undefined;
  useEffect(() => {
    if (staleAgentEffort && value?.kind === "agent") onChange(agentTarget(value.agent));
  }, [onChange, staleAgentEffort, value]);
  useEffect(() => {
    if (view !== "picker" || !catalog.loaded || value?.kind !== "brand" || !value.accountId
      || hasActivePinnedAccount(value, catalog.accounts)) return;
    onChange(requireExplicitModel
      ? brandTarget(value.brand, { model: value.model, effort: value.effort, fast: value.fast })
      : brandTarget(value.brand));
  }, [catalog.accounts, catalog.loaded, onChange, requireExplicitModel, value, view]);
  const pickerValue = view === "picker" && pinnedAccountUnavailable && value?.kind === "brand"
    ? brandTarget(value.brand) : value;
  useEffect(() => { if (view === "picker") searchRef.current?.focus(); }, [view]);
  const close = () => setView("closed");
  const showPicker = () => setView("picker");
  return <>
    <DropdownMenu dir="rtl" open={open} onOpenChange={(next) => {
      if (!next) { setView("closed"); return; }
      setView(showsEfforts(value) && !(requireExplicitModel && value?.kind === "brand" && !value.model) ? "effort" : "picker");
      void catalog.refresh();
    }}>
      <DropdownMenuTrigger asChild disabled={disabled}>
        <button id={triggerId} type="button" disabled={disabled} aria-label={ariaLabel ? `${ariaLabel}: ${label}` : t("Bot veya model: {label}", { label })} title={label}
          className={triggerClassName
            ? `inline-flex w-full min-w-0 items-center justify-between gap-1.5 disabled:cursor-default ${triggerClassName}`
            : "inline-flex h-[26px] w-auto min-w-0 shrink-0 items-center gap-1.5 rounded-md bg-picker-chip px-2 text-left text-xs font-medium text-foreground transition-colors hover:bg-picker-selected data-[state=open]:bg-picker-selected disabled:cursor-default"}
          style={triggerClassName ? undefined : { maxWidth: MODEL_PICKER_CHIP_MAX_WIDTH_PX }}>
          {value?.kind === "agent" ? <AgentAvatar agent={value.agent} size={15} />
            : selectedProvider ? <ProviderLogo provider={selectedProvider} size={15} /> : null}
          <span className="min-w-0 flex-1 truncate">{label}</span>
          {!disabled && <ChevronDown aria-hidden="true" className="size-3.5 shrink-0 text-text-dim" />}
        </button>
      </DropdownMenuTrigger>
      {!disabled && view === "picker" && <PickerMenu agents={agents} catalog={catalog} value={pickerValue}
        requireExplicitModel={requireExplicitModel}
        searchRef={searchRef}
        onSelect={choose} onOpenSettings={onOpenSettings} onCatalogLoaded={onCatalogLoaded} onEscape={close} />}
      {!disabled && view === "effort" && hasEffortOptions(value) && <EffortCard target={value}
        accountId={targetAccountId(value.brand, value, catalog.accounts)}
        modelName={modelLabel(value, catalog.providers, catalog.accounts)} disabled={disabled}
        onSelect={onChange} onCatalogLoaded={onCatalogLoaded} onOpenPicker={showPicker} onEscape={close} />}
      {!disabled && view === "effort" && agentHasEffortOptions(value, catalog.accounts, catalog.providers) && <AgentEffortCard
        target={value} accounts={catalog.accounts} providers={catalog.providers} disabled={disabled}
        onSelect={onChange} onOpenPicker={showPicker} onEscape={close} />}
    </DropdownMenu>
  </>;
}
