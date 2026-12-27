import { readFileSync } from 'fs';
import { join } from 'path';

// Byte-equal copy lives in catalog.data.json (not catalog.json: Jest would
// resolve `../providers/catalog` to the JSON and drop the TS exports).
// 'api': no CLI at all, an HTTP API with a key (or none where key_required is
// absent). Its rows repeat the gateway's preset table, which a Go test holds
// them to (internal/providers).
export type ProviderKind = 'cloud_cli' | 'local' | 'api' | 'coming_soon';

export interface ProviderEntry {
  id: string;
  label: string;
  unit: string;
  kind: ProviderKind;
  config_env?: string;
  command?: string;
  login_args?: string[];
  login_hint?: string;
  base_url?: string;
  key_required?: boolean;
  on_device?: boolean;
  // The CLI has one login for the whole computer: one account of the brand.
  single_login?: boolean;
  logo_id: string;
}

interface CatalogFile {
  providers: ProviderEntry[];
}

function loadCatalog(): ProviderEntry[] {
  const parsed = JSON.parse(readFileSync(join(__dirname, 'catalog.data.json'), 'utf8')) as CatalogFile;
  return parsed.providers;
}

export const PROVIDERS: ProviderEntry[] = loadCatalog();

export function lookupProvider(id: string): ProviderEntry | undefined {
  return PROVIDERS.find((p) => p.id === id);
}

export function requiresLogin(id: string): boolean {
  return lookupProvider(id)?.kind === 'cloud_cli';
}

export function isLocalProvider(id: string): boolean {
  return lookupProvider(id)?.kind === 'local';
}

export function isApiProvider(id: string): boolean {
  return lookupProvider(id)?.kind === 'api';
}

export function isComingSoon(id: string): boolean {
  return lookupProvider(id)?.kind === 'coming_soon';
}
