import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { forgetModelCatalog } from "@/components/app/model-picker";
import { ApiError, apiJson, type AccountLoginJob, type AccountStatus, type Provider } from "@/lib/api";
import { knownServers, LOCAL_ENV } from "@/lib/connection-client";
import { bodylessTargetTail, targetTail } from "@/lib/session-ref";
import { t, tServer } from "@amadeus/chat-core/i18n";

export type LoadState<T> =
  | { kind: "loading" }
  | { kind: "ready"; value: T }
  | { kind: "error"; message: string };

export type LoginState =
  | { kind: "idle" }
  | { kind: "starting"; brand: string }
  | { kind: "running"; brand: string; sessionId: string; authUrl?: string; userCode?: string; installing?: boolean; needsCode?: boolean }
  | { kind: "cancelling"; brand: string }
  | { kind: "finalizing"; brand: string }
  | { kind: "finalize-failed"; brand: string; sessionId: string; error: string }
  | { kind: "done"; brand: string }
  | { kind: "cancelled"; brand: string }
  | { kind: "error"; brand: string; message: string; installCommand?: string; outdated?: boolean; failedInstall?: boolean };

interface ActiveLogin {
  brand: string;
  /** Where the login was started; every later call of it goes there, whatever the page shows. */
  env: string;
  sessionId: string;
  authUrl?: string;
  userCode?: string;
  installing?: boolean;
  /** The CLI waits for a code the person copies from the sign-in page. */
  needsCode?: boolean;
  /** The user asked for the installation, so an error may be the installer's. */
  install?: boolean;
  status: "running" | "finalizing" | "finalize-failed";
  cancelled: boolean;
  cancelInFlight: boolean;
  cancelError?: string;
  finalizeInFlight: boolean;
  pollInFlight: boolean;
  pollTimer?: ReturnType<typeof setInterval>;
}

const LOGIN_POLL_INTERVAL_MS = 2_000;
const loginListeners = new Set<() => void>();
let loginSnapshot: LoginState = { kind: "idle" };
// The environment of the login the snapshot belongs to; a page of another environment sees it as idle.
let loginEnv = LOCAL_ENV;
let activeLogin: ActiveLogin | null = null;
let startingLoginToken: symbol | null = null;
let cancellingLoginToken: symbol | null = null;

function subscribeToLogin(listener: () => void): () => void {
  loginListeners.add(listener);
  return () => loginListeners.delete(listener);
}

function getLoginSnapshot(): LoginState {
  return loginSnapshot;
}

function publishLogin(state: LoginState): void {
  loginSnapshot = state;
  for (const listener of loginListeners) listener();
}

interface OllamaTag {
  name: string;
  capabilities?: string[];
}

interface OllamaTagsResponse {
  models?: OllamaTag[];
}

// What the API account form writes. An empty base_url is the provider's own, an absent api_key keeps the stored one.
export interface ApiAccountInput {
  id: string;
  base_url: string;
  model: string;
  api_key?: string;
}

// A suggestion for a new account's name: the first free "<brand>-<n>".
export function nextAccountId(brand: string, accounts: AccountStatus[]): string {
  const taken = new Set(accounts.map((account) => account.id));
  let n = 1;
  while (taken.has(`${brand}-${n}`)) n += 1;
  return `${brand}-${n}`;
}

export function accountErrorMessage(error: unknown): string {
  if (!(error instanceof ApiError)) return tServer(error instanceof Error ? error.message : String(error));
  try {
    const body = JSON.parse(error.body) as { message?: string | string[] };
    if (Array.isArray(body.message)) return body.message.join(" · ");
    if (body.message) return body.message;
  } catch {
    return error.body || `HTTP ${error.status}`;
  }
  return error.body || `HTTP ${error.status}`;
}

function accountIdForModel(model: string, accounts: AccountStatus[]): string {
  const base = `ollama-${model.replace(/[^a-zA-Z0-9]+/g, "-").replace(/^-+|-+$/g, "")}`;
  const taken = new Set(accounts.filter((account) => account.brand === "ollama").map((account) => account.id));
  if (!taken.has(base)) return base;
  let suffix = 2;
  while (taken.has(`${base}-${suffix}`)) suffix += 1;
  return `${base}-${suffix}`;
}

export function modelIsAdded(model: string, accounts: AccountStatus[]): boolean {
  return accounts.some((account) => account.brand === "ollama" && account.model === model);
}

type MountedFlag = { current: boolean };

function useMountedFlag(): MountedFlag {
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);
  return mounted;
}

function useProviderData(mounted: MountedFlag, env: string) {
  const [providers, setProviders] = useState<LoadState<Provider[]>>({ kind: "loading" });
  const refreshProviders = useCallback(async () => {
    setProviders({ kind: "loading" });
    try {
      const result = await apiJson<{ providers: Provider[] }>("backend", "GET", "/accounts/providers", ...bodylessTargetTail(env));
      if (mounted.current) setProviders({ kind: "ready", value: result.providers ?? [] });
    } catch (error) {
      if (mounted.current) setProviders({ kind: "error", message: accountErrorMessage(error) });
    }
  }, [env, mounted]);
  useEffect(() => { void refreshProviders(); }, [refreshProviders]);
  return { providers, refreshProviders };
}

function useAccountStatusData(mounted: MountedFlag, env: string) {
  const [accounts, setAccounts] = useState<LoadState<AccountStatus[]>>({ kind: "loading" });
  const accountRequest = useRef(0);
  const accountsRef = useRef<AccountStatus[]>([]);
  const refreshAccounts = useCallback(async () => {
    const request = ++accountRequest.current;
    try {
      const rows = await apiJson<AccountStatus[]>("backend", "GET", "/accounts", ...bodylessTargetTail(env));
      if (mounted.current && request === accountRequest.current) {
        accountsRef.current = rows;
        setAccounts({ kind: "ready", value: rows });
      }
    } catch (error) {
      if (mounted.current && request === accountRequest.current) setAccounts({ kind: "error", message: accountErrorMessage(error) });
    }
  }, [env, mounted]);
  useEffect(() => {
    void refreshAccounts();
    const pollId = window.setInterval(() => void refreshAccounts(), 5_000);
    return () => { accountRequest.current += 1; window.clearInterval(pollId); };
  }, [refreshAccounts]);
  return { accounts, accountsRef, refreshAccounts };
}

// Ollama's models are the ones installed on this computer; a server's are not asked for.
function useOllamaModelData(mounted: MountedFlag, enabled: boolean) {
  const [ollamaModels, setOllamaModels] = useState<LoadState<string[]>>({ kind: "loading" });
  const refreshOllamaModels = useCallback(async () => {
    if (!enabled) return;
    setOllamaModels({ kind: "loading" });
    try {
      const result = await apiJson<OllamaTagsResponse>("ollama", "GET", "/api/tags");
      const models = (result.models ?? []).filter(isCompletionModel).map((model) => model.name);
      if (mounted.current) setOllamaModels({ kind: "ready", value: models });
    } catch (error) {
      if (mounted.current) setOllamaModels({ kind: "error", message: accountErrorMessage(error) });
    }
  }, [enabled, mounted]);
  useEffect(() => { void refreshOllamaModels(); }, [refreshOllamaModels]);
  return { ollamaModels, refreshOllamaModels };
}

function isCompletionModel(model: OllamaTag): boolean {
  return !model.capabilities || model.capabilities.includes("completion");
}

const IDLE_LOGIN: LoginState = { kind: "idle" };

// The environment of the login that is still going on, if any: a page that opens again starts there.
export function runningLoginEnv(): string | null {
  return activeLogin || startingLoginToken ? loginEnv : null;
}

function useLoginSession(env: string) {
  const snapshot = useSyncExternalStore(subscribeToLogin, getLoginSnapshot, getLoginSnapshot);
  const here = loginEnv === env;
  // One login at a time: while one runs in another environment, this one cannot start another.
  return { login: here ? snapshot : IDLE_LOGIN, loginElsewhere: !here && runningLoginEnv() !== null, dismissLogin: dismissLoginResult };
}

function useLoginActions(env: string) {
  const startLogin = useCallback(async (brand: string, install = false) => {
    await startLoginSession(brand, install, env);
  }, [env]);
  const cancelLogin = useCallback((brand: string, sessionId: string) => cancelLoginSession(brand, sessionId), []);
  const retryFinalize = useCallback(() => retryFinalizeLogin(), []);
  return { startLogin, cancelLogin, retryFinalize, sendLoginCode: sendCodeToLogin };
}

async function startLoginSession(brand: string, install: boolean, env: string): Promise<void> {
  if (activeLogin || startingLoginToken || cancellingLoginToken) return;
  const token = Symbol("login-start");
  startingLoginToken = token;
  loginEnv = env;
  publishLogin({ kind: "starting", brand });
  try {
    const job = await apiJson<AccountLoginJob>("backend", "POST", "/accounts/login", {
      account_id: `${brand}-${crypto.randomUUID().slice(0, 8)}`, brand, ...(install && { install }),
    }, ...targetTail(env));
    if (startingLoginToken !== token) return;
    startingLoginToken = null;
    const login: ActiveLogin = {
      brand,
      env,
      sessionId: job.session_id,
      authUrl: job.auth_url,
      userCode: job.user_code,
      install,
      status: "running",
      cancelled: false,
      cancelInFlight: false,
      finalizeInFlight: false,
      pollInFlight: false,
    };
    activeLogin = login;
    await applyLoginJob(login, job);
  } catch (error) {
    if (startingLoginToken !== token) return;
    startingLoginToken = null;
    publishLogin({ kind: "error", brand, message: accountErrorMessage(error) });
  }
}

async function cancelLoginSession(brand: string, sessionId: string): Promise<void> {
  const login = activeLogin;
  if (!login || login.brand !== brand || login.sessionId !== sessionId || login.status !== "running" || login.cancelInFlight) return;
  login.cancelInFlight = true;
  const token = Symbol("login-cancel");
  cancellingLoginToken = token;
  publishLogin({ kind: "cancelling", brand });
  try {
    const job = await apiJson<AccountLoginJob>("backend", "POST", `/accounts/login/${encodeURIComponent(sessionId)}/cancel`, ...bodylessTargetTail(login.env));
    if (cancellingLoginToken !== token) return;
    cancellingLoginToken = null;
    if (!isCurrentLogin(login)) return;
    login.cancelInFlight = false;
    await applyLoginJob(login, job);
  } catch (error) {
    if (cancellingLoginToken !== token) return;
    cancellingLoginToken = null;
    if (!isCurrentLogin(login)) return;
    login.cancelInFlight = false;
    if (login.status !== "running") return;
    if (error instanceof ApiError && error.status === 404) {
      clearActiveLogin(login, { kind: "cancelled", brand });
      return;
    }
    login.cancelError = t("İptal başarısız: {accountErrorMessage}. Yeniden denemek için Tamam'a basın.", { accountErrorMessage: accountErrorMessage(error) });
    publishLogin({ kind: "error", brand, message: login.cancelError });
  }
}

function dismissLoginResult(): void {
  if (loginSnapshot.kind === "finalize-failed" && activeLogin && isCurrentLogin(activeLogin)) {
    clearActiveLogin(activeLogin, { kind: "idle" });
    return;
  }
  if (loginSnapshot.kind === "error" && activeLogin?.cancelError && isCurrentLogin(activeLogin)) {
    const login = activeLogin;
    login.cancelError = undefined;
    publishLogin({ kind: "running", brand: login.brand, sessionId: login.sessionId, authUrl: login.authUrl, userCode: login.userCode, installing: login.installing, needsCode: login.needsCode });
    return;
  }
  if (["done", "cancelled", "error"].includes(loginSnapshot.kind)) publishLogin({ kind: "idle" });
}

function isCurrentLogin(login: ActiveLogin): boolean {
  return activeLogin === login && !login.cancelled && activeLogin.sessionId === login.sessionId;
}

function startLoginPolling(login: ActiveLogin): void {
  if (!isCurrentLogin(login) || login.status !== "running" || login.pollTimer !== undefined) return;
  // Keep polling after Accounts closes so browser-completed logins are finalized; the backend login timeout bounds this.
  login.pollTimer = setInterval(() => void pollActiveLogin(login), LOGIN_POLL_INTERVAL_MS);
}

function stopLoginPolling(login: ActiveLogin): void {
  if (login.pollTimer !== undefined) clearInterval(login.pollTimer);
  login.pollTimer = undefined;
}

function clearActiveLogin(login: ActiveLogin, result: LoginState): void {
  if (!isCurrentLogin(login)) return;
  stopLoginPolling(login);
  login.cancelled = true;
  activeLogin = null;
  cancellingLoginToken = null;
  publishLogin(result);
}

async function applyLoginJob(login: ActiveLogin, job: AccountLoginJob): Promise<void> {
  if (!isCurrentLogin(login) || login.status !== "running") return;
  if (job.status === "running") {
    login.status = "running";
    login.authUrl = job.auth_url ?? login.authUrl;
    login.userCode = job.user_code ?? login.userCode;
    login.installing = job.installing === true;
    login.needsCode = job.needs_code === true;
    if (login.cancelInFlight) {
      publishLogin({ kind: "cancelling", brand: login.brand });
    } else if (login.cancelError) {
      publishLogin({ kind: "error", brand: login.brand, message: login.cancelError });
    } else {
      publishLogin({ kind: "running", brand: login.brand, sessionId: login.sessionId, authUrl: login.authUrl, userCode: login.userCode, installing: login.installing, needsCode: login.needsCode });
    }
    startLoginPolling(login);
  } else if (job.status === "done") {
    await finalizeLoginSession(login);
  } else if (job.status === "cancelled") {
    clearActiveLogin(login, { kind: "cancelled", brand: login.brand });
  } else {
    clearActiveLogin(login, { kind: "error", brand: login.brand, message: job.error_message || t("Giriş başarısız"), installCommand: job.install_command, outdated: job.outdated,
      failedInstall: login.install && !!job.install_command });
  }
}

async function finalizeLoginSession(login: ActiveLogin, retry = false): Promise<void> {
  const canRetry = retry && login.status === "finalize-failed";
  if (!isCurrentLogin(login) || login.finalizeInFlight || (login.status !== "running" && !canRetry)) return;
  login.finalizeInFlight = true;
  login.status = "finalizing";
  stopLoginPolling(login);
  publishLogin({ kind: "finalizing", brand: login.brand });
  try {
    await apiJson("backend", "POST", `/accounts/login/${encodeURIComponent(login.sessionId)}/finalize`, ...bodylessTargetTail(login.env));
    if (isCurrentLogin(login)) clearActiveLogin(login, { kind: "done", brand: login.brand });
  } catch (error) {
    if (isCurrentLogin(login)) {
      const message = accountErrorMessage(error);
      login.status = "finalize-failed";
      publishLogin({ kind: "finalize-failed", brand: login.brand, sessionId: login.sessionId, error: message });
    }
  } finally {
    login.finalizeInFlight = false;
  }
}

async function retryFinalizeLogin(): Promise<void> {
  const login = activeLogin;
  if (!login || login.status !== "finalize-failed") return;
  await finalizeLoginSession(login, true);
}

// A login on a server that was removed or signed out can never end by itself.
function serverIsGone(env: string): boolean {
  const list = knownServers();
  return env !== LOCAL_ENV && list !== null && !list.servers.some((server) => server.id === env && server.signed_in);
}

// The code the person copied from the sign-in page. It goes only to the login's own environment and is never kept
// or logged; the job answer that comes back is applied like a poll's.
export async function sendCodeToLogin(sessionId: string, code: string): Promise<void> {
  const login = activeLogin;
  if (!login || login.sessionId !== sessionId || login.status !== "running" || login.cancelInFlight) return;
  const job = await apiJson<AccountLoginJob>("backend", "POST", `/accounts/login/${encodeURIComponent(sessionId)}/code`, { code }, ...targetTail(login.env));
  if (isCurrentLogin(login)) await applyLoginJob(login, job);
}

async function pollActiveLogin(login: ActiveLogin): Promise<void> {
  if (!isCurrentLogin(login) || login.status !== "running" || login.pollInFlight) return;
  if (serverIsGone(login.env)) {
    clearActiveLogin(login, { kind: "error", brand: login.brand, message: t("Sunucu artık kullanılamıyor.") });
    return;
  }
  login.pollInFlight = true;
  try {
    const job = await apiJson<AccountLoginJob>("backend", "GET", `/accounts/login/${encodeURIComponent(login.sessionId)}`, ...bodylessTargetTail(login.env));
    if (!isCurrentLogin(login)) return;
    await applyLoginJob(login, job);
  } catch (error) {
    if (isCurrentLogin(login) && login.status === "running" && error instanceof ApiError && error.status >= 400 && error.status < 500) {
      if (error.status === 404) clearActiveLogin(login, { kind: "cancelled", brand: login.brand });
    }
    // Nonterminal polling errors retry on the next poll interval.
  } finally {
    login.pollInFlight = false;
  }
}

function useAccountMutations(accountsRef: { current: AccountStatus[] }, refreshAccounts: () => Promise<void>, env: string) {
  const addOllamaModel = useCallback(async (model: string) => {
    const id = accountIdForModel(model, accountsRef.current);
    await apiJson("backend", "POST", "/accounts", { id, brand: "ollama", model }, ...targetTail(env));
    await refreshAccounts();
  }, [accountsRef, env, refreshAccounts]);
  const createApiAccount = useCallback(async (brand: string, input: ApiAccountInput) => {
    const { id, api_key, base_url, model } = input;
    await apiJson("backend", "POST", "/accounts", {
      id, brand, ...(base_url ? { base_url } : {}), ...(model ? { model } : {}), ...(api_key ? { api_key } : {}),
    }, ...targetTail(env));
    forgetModelCatalog(brand, id, env);
    await refreshAccounts();
  }, [env, refreshAccounts]);
  const updateApiAccount = useCallback(async (brand: string, input: ApiAccountInput) => {
    const { id, api_key, base_url, model } = input;
    await apiJson("backend", "PUT", `/accounts/${encodeURIComponent(id)}`, { base_url, model, ...(api_key ? { api_key } : {}) }, ...targetTail(env));
    forgetModelCatalog(brand, id, env);
    await refreshAccounts();
  }, [env, refreshAccounts]);
  const removeAccount = useCallback(async (id: string) => {
    await apiJson("backend", "DELETE", `/accounts/${encodeURIComponent(id)}`, ...bodylessTargetTail(env));
    await refreshAccounts();
  }, [env, refreshAccounts]);
  const removeBrandAccounts = useCallback((brand: string) => removeAccountsForBrand(brand, accountsRef.current, refreshAccounts, env), [accountsRef, env, refreshAccounts]);
  return { addOllamaModel, createApiAccount, updateApiAccount, removeAccount, removeBrandAccounts };
}

async function removeAccountsForBrand(brand: string, accounts: AccountStatus[], refreshAccounts: () => Promise<void>, env: string) {
  const rows = accounts.filter((account) => account.brand === brand);
  const results = await Promise.allSettled(rows.map((account) =>
    apiJson("backend", "DELETE", `/accounts/${encodeURIComponent(account.id)}`, ...bodylessTargetTail(env))));
  await refreshAccounts();
  const failure = results.find((result) => result.status === "rejected");
  if (failure?.status === "rejected") throw new Error(accountErrorMessage(failure.reason));
}

// `env`: this computer ("local") or a server id; everything the page reads and writes goes there.
export function useAccounts(env: string = LOCAL_ENV) {
  const mounted = useMountedFlag();
  const providerData = useProviderData(mounted, env);
  const accountData = useAccountStatusData(mounted, env);
  const modelData = useOllamaModelData(mounted, env === LOCAL_ENV);
  const loginData = useLoginSession(env);
  const loginActions = useLoginActions(env);
  const mutations = useAccountMutations(accountData.accountsRef, accountData.refreshAccounts, env);
  useEffect(() => {
    if (loginData.login.kind === "done") void accountData.refreshAccounts();
  }, [accountData.refreshAccounts, loginData.login.kind]);
  return {
    ...providerData, ...accountData, ...modelData,
    login: loginData.login,
    loginElsewhere: loginData.loginElsewhere,
    ...loginActions,
    ...mutations,
    dismissLogin: loginData.dismissLogin,
  };
}
