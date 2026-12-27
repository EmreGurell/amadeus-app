import { useEffect, useSyncExternalStore } from "react";
import { apiJson } from "@/lib/api";
import { accountDisplayLabel, type AccountsUsage, type ProviderUsageAccount } from "@/lib/provider-usage";

// Display labels of account ids (L1): a usage-limit card, a limit or waiting line and an account switch notice name
// an account by its label ("Claude hesabı 2"), never by its id. The list is the one the status bar labels from (GET
// /v1/accounts/usage, which only reads snapshots), loaded once per app run on first need and again at most once a
// minute. Until it has loaded, and for an id it does not hold, there is no label: callers then name only the brand.

const REFRESH_MS = 60_000;
let accounts: readonly ProviderUsageAccount[] | null = null;
let loadedAt = 0;
let inFlight = false;
const listeners = new Set<() => void>();

function refresh(): void {
  if (inFlight || (accounts && Date.now() - loadedAt < REFRESH_MS)) return;
  inFlight = true;
  let request: Promise<AccountsUsage>;
  try {
    request = apiJson<AccountsUsage>("gateway", "GET", "/v1/accounts/usage", undefined, 8000);
  } catch {
    inFlight = false;
    return;
  }
  void Promise.resolve(request).then((usage) => {
    accounts = Array.isArray(usage?.accounts) ? usage.accounts : [];
    loadedAt = Date.now();
    for (const listener of [...listeners]) listener();
  }, () => { /* No labels; brand only. */ }).finally(() => { inFlight = false; });
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}
const snapshot = () => accounts;

/** The labels of the given account ids (undefined for none). Loads the account list only when there is an id. */
export function useAccountLabels(...ids: (string | undefined)[]): (string | undefined)[] {
  const list = useSyncExternalStore(subscribe, snapshot, snapshot);
  const wanted = ids.some(Boolean);
  useEffect(() => { if (wanted) refresh(); }, [wanted]);
  return ids.map((id) => accountDisplayLabel(id, list));
}

/** Tests: forget the loaded list. */
export function resetAccountLabelsForTests(list: readonly ProviderUsageAccount[] | null = null): void {
  accounts = list;
  loadedAt = list ? Date.now() : 0;
  inFlight = false;
  for (const listener of [...listeners]) listener();
}
