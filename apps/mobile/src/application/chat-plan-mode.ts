// Sohbete özel plan modu (masaüstü hooks/use-chat-plan-mode.ts). Her seçim kapsama göre bellekte tutulur; kayıtlı sohbet
// (`session:<id>`) ayrıca KeyValueStore'a yazılır (masaüstü anahtarı `amadeus.plan-mode.<kapsam>`, açıkken "1", kapalıyken
// anahtar silinir: use-chat-plan-mode.ts:7,28-29). Taslak (`draft:<n>`) yalnız bellekte kalır; ilk mesaj sohbeti yaratınca
// seçimi kayıtlı sohbete taşınır ve taslak o sohbete bağlanır (sonraki yazmalar ikisine de gider; bkz. movePlanModeToSession,
// unlinkPlanMode). Depo okuması asenkron: yüklenene kadar kapalı sayılır, okununca güncellenir.
// Okuma/yazma hataları arayüzü bozmaz.
import type { KeyValueStore } from '../domain/repositories.ts';
import { isNativeBrand } from './native-brands.ts';

const storageKey = (scope: string): string => `amadeus.plan-mode.${scope}`;
const chosen = new Map<string, boolean>();
// Değeri belli olan kapsamlar: depodan okunmuş ya da kullanıcı yazmış. Geç gelen okuma, yazılmış bir seçimi ezmez.
const resolved = new Set<string>();
const loading = new Set<string>();
// Draft scope -> the saved chat scope its first message created (see movePlanModeToSession).
const linked = new Map<string, string>();
const listeners = new Set<() => void>();
let storage: KeyValueStore | null = null;

/** Kayıtlı sohbetlerin kalıcı deposunu bağlar (container.ts). */
export function bindPlanModeStorage(store: KeyValueStore | null): void { storage = store; }

let draftCounter = 0;
export const newDraftScope = (): string => `draft:${++draftCounter}`;
export const sessionScope = (sessionId: number): string => `session:${sessionId}`;
const persists = (scope: string): boolean => scope.startsWith('session:');

export function readPlanMode(scope: string): boolean {
  return chosen.get(scope) === true;
}

export function writePlanMode(scope: string, on: boolean): void {
  writeOne(scope, on);
  // A saved new chat stays on screen under its draft scope, so a later toggle there must reach the saved chat too.
  const saved = linked.get(scope);
  if (saved !== undefined) writeOne(saved, on);
}

function writeOne(scope: string, on: boolean): void {
  const changed = readPlanMode(scope) !== on;
  if (!changed && resolved.has(scope)) return;
  resolved.add(scope);
  if (changed) {
    if (on) chosen.set(scope, true); else chosen.delete(scope);
    listeners.forEach((listener) => listener());
  }
  persist(scope, on);
}

function persist(scope: string, on: boolean): void {
  if (!storage || !persists(scope)) return;
  const key = storageKey(scope);
  try {
    (on ? storage.set(key, '1') : storage.remove(key)).catch(() => console.warn('Plan modu tercihi kaydedilemedi.'));
  } catch {
    console.warn('Plan modu tercihi kaydedilemedi.');
  }
}

/** Kayıtlı sohbetin saklanmış seçimini bir kez okur; okuma sürerken kullanıcı seçtiyse onun seçimi korunur. */
export async function loadPlanMode(scope: string): Promise<void> {
  if (!storage || !persists(scope) || resolved.has(scope) || loading.has(scope)) return;
  loading.add(scope);
  try {
    const value = await storage.get(storageKey(scope));
    if (resolved.has(scope)) return;
    resolved.add(scope);
    if (value === '1') { chosen.set(scope, true); listeners.forEach((listener) => listener()); }
  } catch {
    console.warn('Plan modu tercihi okunamadı.');
  } finally {
    loading.delete(scope);
  }
}

export function subscribePlanMode(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

// Gateway'in native ana sohbete yönlendirdiği markalar (H3.6g): sağlayıcı kataloğunun "api" türü, eşleşilen sunucunun
// GET /accounts/providers yanıtından (native-brands.ts). Yanıt gelene kadar ya da okunamazsa yerleşik YEDEK liste
// (FALLBACK_NATIVE_BRANDS) kullanılır. Eksik kalırsa anahtar görünmez (güvenli taraf); fazladan bir marka gateway'den 400 alır.
// Masaüstü chatPlanAvailable (provider-brands.ts): Claude hedefi, ya da bir native markanın ajanı. Native ana sohbet
// yalnız ajanla açılır; ajansız bir marka hedefinde plan modu yok.
export const planModeAvailable = (brand: string, agent = false): boolean =>
  brand === 'claude' || (agent && isNativeBrand(brand));

// Taslağın seçimi, ilk mesajın yarattığı kayıtlı sohbete geçer (use-chat-session.ts:758). Taslak olduğu gibi kalır:
// ekranda hâlâ o kapsamı okuyan sohbet açıktır.
//
// Both halves of the fix are needed: copying the real value (true or false) alone is not enough, because this runs only
// after a turn is saved. A toggle made after the last save (plan on, first turn sent, then switched off) would never
// reach the saved chat, and reopening it from the list would show plan mode on again. So the draft is also linked to the
// saved chat, and from then on every write to the draft scope is mirrored there (writePlanMode).
export function movePlanModeToSession(draftScope: string, sessionId: number): void {
  const saved = sessionScope(sessionId);
  linked.set(draftScope, saved);
  writeOne(saved, readPlanMode(draftScope));
}

// The conversation that owns a draft scope calls this when it unmounts. NewChatView keeps one draft scope but remounts
// the conversation for a new target; without this the next conversation's toggles (before its own first save) would be
// mirrored into the previous conversation's saved chat.
export function unlinkPlanMode(draftScope: string): void {
  linked.delete(draftScope);
}

// Plan onaylandı ("once" başarıyla gitti): o sohbetin plan modu kapanır (masaüstü closeActivePlanMode, plan-approval-card.tsx:65).
// Taslak kapsamı ve - ilk tur kaydedilip seçim taşındıysa - kayıtlı sohbetin kapsamı birlikte kapatılır.
export function closePlanModeAfterApproval(scope: string, sessionId: number | null): void {
  writePlanMode(scope, false);
  if (sessionId !== null) writePlanMode(sessionScope(sessionId), false);
}

// Bir turun isteğine girecek değer: yalnız plan modu sunulan hedefte ve açıkken.
export const planModeForTurn = (scope: string, brand: string, agent = false): boolean => planModeAvailable(brand, agent) && readPlanMode(scope);

/** Testler için. */
export function resetPlanModeMemory(): void { chosen.clear(); resolved.clear(); loading.clear(); linked.clear(); storage = null; }
