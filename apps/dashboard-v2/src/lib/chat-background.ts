import { t } from "@amadeus/chat-core/i18n";
// The chat background: an ASCII scene behind the transcript, or none. This module holds only the choice and its
// labels; the scenes themselves (lib/ascii-scenes) are loaded when one is shown.
export const CHAT_BACKGROUND_SCENES = [
  { id: "wig", label: t("Peruk"), description: t("Amadeus'un peruğu, çevresinde seyrek ve minik notalar.") },
  { id: "sky-face", label: t("Göğün Yüzü"), description: t("Gök tanrısı: saçı göğe karışan bir yüz, gözleri iki yıldız.") },
  { id: "uranus", label: t("Uranüs"), description: t("Yana yatık gezegen, dik duran ince halkaları ve uyduları.") },
  { id: "star-wheel", label: t("Yıldız Çarkı"), description: t("Gök, yeryüzünün üstünde döner; yıldızlar iz bırakır.") },
  { id: "celestial-sphere", label: t("Gök Küresi"), description: t("İç içe dönen halkalar, ortada küçük bir dünya.") },
  { id: "black-hole", label: t("Kara Delik"), description: t("Çevresinde ışık bükülen, ağır ağır dönen bir halka.") },
  { id: "ringed-planet", label: t("Halkalı Gezegen"), description: t("Bulut kuşakları akan dev bir gezegen.") },
  { id: "night-sea", label: t("Gece Denizi"), description: t("Ay ışığı dalgalarda kırılır.") },
  { id: "misty-mountains", label: t("Sisli Dağlar"), description: t("Kat kat dağlar ve aralarından geçen sis.") },
  { id: "aurora", label: t("Kuzey Işıkları"), description: t("Gökyüzünde dalgalanan ışık perdeleri.") },
  { id: "silk", label: t("İpek"), description: t("Kendi içine kıvrılan yumuşak bir kumaş.") },
] as const;

export type ChatBackgroundScene = (typeof CHAT_BACKGROUND_SCENES)[number]["id"];
export type ChatBackgroundChoice = ChatBackgroundScene | "none";

export interface ChatBackgroundPreference {
  scene: ChatBackgroundChoice;
  // Percent; how strongly the characters stand out from the page.
  brightness: number;
  // Percent; how much of what is behind the window shows through the page, with or without a scene.
  transparency: number;
}

export const MIN_BRIGHTNESS = 20;
export const MAX_BRIGHTNESS = 100;
// Past this, light text is lost over a light desktop.
export const MAX_TRANSPARENCY = 80;

const STORAGE_KEY = "amadeus.v2.chat-background";
const DEFAULT_PREFERENCE: ChatBackgroundPreference = { scene: "none", brightness: 60, transparency: 38 };

const listeners = new Set<() => void>();
let current: ChatBackgroundPreference | null = null;

function percent(value: unknown, min: number, max: number, fallback: number): number {
  return typeof value === "number" && Number.isFinite(value) ? Math.min(max, Math.max(min, Math.round(value))) : fallback;
}

function normalize(value: Partial<ChatBackgroundPreference> | null): ChatBackgroundPreference {
  const known = CHAT_BACKGROUND_SCENES.some((scene) => scene.id === value?.scene);
  return {
    scene: known ? value!.scene! : DEFAULT_PREFERENCE.scene,
    brightness: percent(value?.brightness, MIN_BRIGHTNESS, MAX_BRIGHTNESS, DEFAULT_PREFERENCE.brightness),
    transparency: percent(value?.transparency, 0, MAX_TRANSPARENCY, DEFAULT_PREFERENCE.transparency),
  };
}

// The same object until the choice changes, as useSyncExternalStore requires.
export function readChatBackground(): ChatBackgroundPreference {
  if (current) return current;
  try {
    current = normalize(JSON.parse(window.localStorage.getItem(STORAGE_KEY) ?? "null"));
  } catch {
    current = DEFAULT_PREFERENCE;
  }
  return current;
}

export function applyChatTransparency(): void {
  document.documentElement.style.setProperty("--chat-page-alpha", String((100 - readChatBackground().transparency) / 100));
}

export function writeChatBackground(patch: Partial<ChatBackgroundPreference>): void {
  current = normalize({ ...readChatBackground(), ...patch });
  try {
    window.localStorage.setItem(STORAGE_KEY, JSON.stringify(current));
  } catch {
    // Storage is full or blocked: the choice still holds until the window closes.
  }
  applyChatTransparency();
  listeners.forEach((listener) => listener());
}

export function subscribeChatBackground(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

// Other windows (a detached chat) follow through the storage event, also while nothing here shows a background.
window.addEventListener("storage", (event) => {
  if (event.key !== STORAGE_KEY && event.key !== null) return;
  current = null;
  applyChatTransparency();
  listeners.forEach((listener) => listener());
});
