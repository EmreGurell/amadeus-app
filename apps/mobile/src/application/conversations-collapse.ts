import type { KeyValueStore } from '../domain/repositories.ts';

// Masaüstü app-sidebar.tsx:98: anahtar ve değer biçimi ("true"/"false") birebir aynı.
export const CONVERSATIONS_COLLAPSE_STORAGE_KEY = 'amadeus.v2.sidebar.collapsedConversations';

// Okunamazsa ya da kayıt yoksa bölüm açık sayılır (app-sidebar.tsx:228-231).
export async function loadConversationsCollapsed(store: KeyValueStore): Promise<boolean> {
  try { return (await store.get(CONVERSATIONS_COLLAPSE_STORAGE_KEY)) === 'true'; }
  catch { return false; }
}

// Yazma hatası uyarı verir, arayüzü bozmaz (app-sidebar.tsx:520-521).
export async function saveConversationsCollapsed(store: KeyValueStore, collapsed: boolean): Promise<void> {
  try { await store.set(CONVERSATIONS_COLLAPSE_STORAGE_KEY, String(collapsed)); }
  catch { console.warn('Sohbetler bölümü tercihi kaydedilemedi.'); }
}
