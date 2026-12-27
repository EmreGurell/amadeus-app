// Effort for an agent of a native ("api") brand, the desktop rule (model-picker.tsx nativeAgentRuntime /
// nativeAgentEfforts, H3.6d): the levels come only from that agent's model entry in the provider's model list as the
// gateway returns it (GET /v1/models). No fixed fallback list: a model that lists none, a list not loaded yet, or a
// list that failed to load all mean no effort choice. Claude / Codex agents never get one (the bridge is unchanged).
import type { Agent, BrandAccount, MobileConnectionConfig, ModelCatalog } from '../domain/entities.ts';
import type { ModelCatalogRepository } from '../domain/repositories.ts';
import { isNativeBrand } from './native-brands.ts';

// Catalogs are per account: two accounts of one brand may have different lists.
export const accountCatalogKey = (brand: string, accountId: string): string => `${brand}\u0000${accountId}`;

// The account and model a native agent's chat runs on, as the gateway resolves them (H3.1c): the agent's pinned
// account, else the first active account of its brand; the agent's own model, else the account's.
export function nativeAgentRuntime(agent: Agent, accounts: readonly BrandAccount[]): { accountId: string; model: string } {
  const accountId = agent.accountId || accounts.find((account) => account.brand === agent.brand && account.active)?.id || '';
  const account = accounts.find((option) => option.id === accountId);
  return { accountId, model: agent.model || account?.model || '' };
}

// Which catalog a native agent's efforts are read from; null when it takes none (not native, no account or model).
export function nativeAgentCatalogKey(agent: Agent, accounts: readonly BrandAccount[], native = isNativeBrand): string | null {
  if (!native(agent.brand)) return null;
  const { accountId, model } = nativeAgentRuntime(agent, accounts);
  return accountId && model ? accountCatalogKey(agent.brand, accountId) : null;
}

// [] for an agent that takes none; null while its list is not loaded (or failed to load).
export function nativeAgentEfforts(agent: Agent, accounts: readonly BrandAccount[] | null,
  catalogs: Readonly<Record<string, ModelCatalog>>, native = isNativeBrand): string[] | null {
  if (!native(agent.brand)) return [];
  if (!accounts) return null;
  const key = nativeAgentCatalogKey(agent, accounts, native);
  if (!key) return [];
  const catalog = catalogs[key];
  if (!catalog) return null;
  const { model } = nativeAgentRuntime(agent, accounts);
  return catalog.models.find((entry) => entry.id === model)?.efforts ?? [];
}

// What the effort menu offers: nothing until the list is in.
export function agentEffortOptions(agent: Agent, accounts: readonly BrandAccount[] | null,
  catalogs: Readonly<Record<string, ModelCatalog>>, native = isNativeBrand): string[] {
  return nativeAgentEfforts(agent, accounts, catalogs, native) ?? [];
}

// Reads the list a native agent's efforts come from. Resolves null when the agent takes none (no request is made);
// rejects when the accounts or the list cannot be read.
export async function loadNativeAgentCatalog(repository: ModelCatalogRepository, config: MobileConnectionConfig, agent: Agent,
  accounts: readonly BrandAccount[], native = isNativeBrand): Promise<{ key: string; catalog: ModelCatalog } | null> {
  const key = nativeAgentCatalogKey(agent, accounts, native);
  if (!key) return null;
  const { accountId } = nativeAgentRuntime(agent, accounts);
  return { key, catalog: await repository.models(config, agent.brand, accountId) };
}
