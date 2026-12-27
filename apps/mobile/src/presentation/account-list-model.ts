import type { AccountSummary } from '../domain/entities.ts';
import { providerBrand } from '../application/provider-brand.ts';

export type AccountKind = 'API' | 'Abonelik' | 'Yerel';

// One row of the read-only account screen. What it can show is exactly these fields: no key, key reference, file path
// or URL exists here to be shown by mistake.
export interface AccountRowView {
  key: string;
  brand: string;
  brandLabel: string;
  name: string;
  kind: AccountKind;
  active: boolean;
  statusLabel: string;
  model: string | null;
  // Only for an API account: the public host name of its brand's server.
  host: string | null;
  // Only for an API account: it talks to a URL of its own. The screen shows CUSTOM_ENDPOINT_LABEL, never a name.
  customEndpoint: boolean;
}

export const ACCOUNTS_MANAGED_ON_DESKTOP = 'Hesaplar masaüstü uygulamasından eklenir ve düzenlenir.';
export const CUSTOM_ENDPOINT_LABEL = 'Özel uç';

// What the row says about where the account connects: the public host, the fixed custom label, or nothing.
export function endpointText(row: Pick<AccountRowView, 'host' | 'customEndpoint'>): string | null {
  return row.customEndpoint ? CUSTOM_ENDPOINT_LABEL : row.host;
}

// API: a brand the gateway runs on its native loop (the catalog's "api" kind), or any account with an API key.
// Local: a keyless account on this network (Ollama). Everything else is a signed-in subscription.
export function accountKind(account: AccountSummary, isNativeBrand: (brand: string) => boolean): AccountKind {
  if (isNativeBrand(account.brand) || account.auth === 'api-key') return 'API';
  if (account.local) return 'Yerel';
  return 'Abonelik';
}

export function accountRowView(account: AccountSummary, isNativeBrand: (brand: string) => boolean): AccountRowView {
  const kind = accountKind(account, isNativeBrand);
  return {
    key: `${account.brand}\u0000${account.id}`,
    brand: account.brand,
    brandLabel: providerBrand(account.brand)?.label ?? account.brand,
    name: account.id,
    kind,
    active: account.active,
    statusLabel: account.active ? 'Etkin' : 'Kapalı',
    model: account.model ?? null,
    host: kind === 'API' && !account.endpointCustom ? account.endpointHost : null,
    customEndpoint: kind === 'API' && account.endpointCustom,
  };
}

export function accountRowsView(accounts: readonly AccountSummary[], isNativeBrand: (brand: string) => boolean): AccountRowView[] {
  return accounts.map((account) => accountRowView(account, isNativeBrand));
}
