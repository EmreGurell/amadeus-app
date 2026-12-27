// Which brands the gateway runs on its native loop: the provider catalog's "api" kind (gateway accounts.NativeOnlyBrand,
// openaicompat preset table; desktop isNativeOnlyBrand reads the same catalog). Read from the paired server's
// GET /accounts/providers; until that answer is in, or when it fails or is malformed, the fixed list below is used, so
// nothing regresses against the phone's earlier hard-coded behaviour.
import type { MobileConnectionConfig } from '../domain/entities.ts';
import type { ProvidersRepository } from '../domain/repositories.ts';
import { connectionKey as serverKey } from './connection-key.ts';

// Fallback only (H3.6g list). A brand added to the gateway later reaches the phone through the catalog answer.
export const FALLBACK_NATIVE_BRANDS: readonly string[] = ['openrouter', 'deepseek', 'moonshot', 'lmstudio', 'openai-compat'];

// How long a stored native agent chat waits for this list before its session is built (its effort depends on it);
// after that the fallback list decides.
export const NATIVE_BRANDS_WAIT_MS = 3000;

let learned: readonly string[] | null = null;
// The server the learned list came from; another paired server's answer is not this one's.
let learnedFor: string | null = null;
let pendingFor: string | null = null;
// The server whose last read failed (the fallback is its answer until a retry succeeds).
let failedFor: string | null = null;
const listeners = new Set<() => void>();

const notify = (): void => { listeners.forEach((listener) => listener()); };

// Whether this server's answer is in: read, or its read failed (the fallback stands). False while it is being read
// and for any other server.
export function nativeBrandsSettled(config: MobileConnectionConfig): boolean {
  const key = serverKey(config);
  return learnedFor === key || (failedFor === key && pendingFor !== key);
}

export function nativeBrands(): readonly string[] {
  return learned ?? FALLBACK_NATIVE_BRANDS;
}

export function isNativeBrand(brand: string | null | undefined): boolean {
  return Boolean(brand) && nativeBrands().includes(brand as string);
}

export function subscribeNativeBrands(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

// Reads the catalog once per paired server. A failure keeps the fallback and is retried on the next call.
export async function loadNativeBrands(repository: ProvidersRepository, config: MobileConnectionConfig): Promise<void> {
  const key = serverKey(config);
  if (learnedFor === key || pendingFor === key) return;
  if (learnedFor !== null) { learned = null; learnedFor = null; notify(); }
  pendingFor = key;
  try {
    const brands = await repository.apiBrands(config);
    if (pendingFor !== key) return;
    learned = brands;
    learnedFor = key;
    if (failedFor === key) failedFor = null;
  } catch {
    console.warn('Sağlayıcı kataloğu okunamadı; yerleşik native marka listesi kullanılıyor.');
    if (pendingFor === key) failedFor = key;
  } finally {
    if (pendingFor === key) { pendingFor = null; notify(); }
  }
}

/** Testler için. */
export function resetNativeBrands(): void { learned = null; learnedFor = null; pendingFor = null; failedFor = null; listeners.clear(); }
