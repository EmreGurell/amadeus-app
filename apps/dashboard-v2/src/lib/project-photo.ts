import { t } from "@amadeus/chat-core/i18n";
const PREFIX = "amadeus.v2.projectPhoto:";
const CHANGE = "amadeus:project-photo";
export const MAX_PROJECT_PHOTO_LENGTH = 160_000;
export function validProjectPhoto(value: unknown): value is string {
  return typeof value === "string" && value.length <= MAX_PROJECT_PHOTO_LENGTH
    && /^data:image\/(?:png|jpeg|webp);base64,[A-Za-z0-9+/]+={0,2}$/.test(value);
}
function key(id: number) {
  if (!Number.isSafeInteger(id) || id <= 0) throw new Error(t("Geçersiz proje."));
  return `${PREFIX}${id}`;
}
export function readProjectPhoto(id: number | undefined): string | null {
  if (id === undefined || typeof window === "undefined") return null;
  try { const value = localStorage.getItem(key(id)); return validProjectPhoto(value) ? value : null; }
  catch { return null; }
}
export function writeProjectPhoto(id: number, value: string | null) {
  const storageKey = key(id);
  if (value !== null && !validProjectPhoto(value)) throw new Error(t("Fotoğraf kullanılamıyor."));
  try { if (value === null) localStorage.removeItem(storageKey); else localStorage.setItem(storageKey, value); }
  catch { throw new Error(t("Fotoğraf bu bilgisayara kaydedilemedi.")); }
  window.dispatchEvent(new Event(CHANGE));
}
export function subscribeProjectPhotos(notify: () => void) {
  const storage = (event: StorageEvent) => { if (event.key === null || event.key.startsWith(PREFIX)) notify(); };
  window.addEventListener(CHANGE, notify); window.addEventListener("storage", storage);
  return () => { window.removeEventListener(CHANGE, notify); window.removeEventListener("storage", storage); };
}

export async function prepareProjectPhoto(file: File): Promise<string> {
  if (!["image/png", "image/jpeg", "image/webp"].includes(file.type)) throw new Error(t("PNG, JPG veya WebP seç."));
  if (file.size === 0 || file.size > 5 * 1024 * 1024) throw new Error(t("Fotoğraf en fazla 5 MB olabilir."));
  const url = URL.createObjectURL(file);
  try {
    const image = new Image(); image.src = url; await image.decode();
    const { naturalWidth: width, naturalHeight: height } = image;
    if (!width || !height || width * height > 32_000_000) throw new Error(t("Fotoğraf çok büyük."));
    const canvas = document.createElement("canvas"); canvas.width = canvas.height = 256;
    const context = canvas.getContext("2d"); if (!context) throw new Error(t("Fotoğraf hazırlanamadı."));
    const side = Math.min(width, height);
    context.drawImage(image, (width - side) / 2, (height - side) / 2, side, side, 0, 0, 256, 256);
    const value = canvas.toDataURL("image/webp", .88);
    if (!validProjectPhoto(value)) throw new Error(t("Daha küçük bir fotoğraf seç."));
    return value;
  } catch (error) {
    if (error instanceof Error && [t("Fotoğraf çok büyük."), t("Fotoğraf hazırlanamadı."), t("Daha küçük bir fotoğraf seç.")].includes(error.message)) throw error;
    throw new Error(t("Fotoğraf açılamadı. Başka bir görsel seç."));
  } finally { URL.revokeObjectURL(url); }
}
