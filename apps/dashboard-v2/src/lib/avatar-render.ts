// The one adapter between the desktop's avatar system and the backend.
//
// The backend stores an opaque `source` and a rendered square PNG; mobile only
// ever shows that PNG. So if the avatar system changes, only this file, the
// bot-character files and the avatar editor have to change: every other layer
// keeps dealing with "a PNG plus an opaque source".
import type { AgentAvatarUpload, StoredAvatar } from "@/lib/api";
import { parseCharacter } from "@/lib/bot-character";
import { paintCharacter } from "@/lib/bot-character-gl";
import { t } from "@amadeus/chat-core/i18n";

export const AVATAR_PNG_SIZE = 256;
export const CHARACTER_SYSTEM = "amadeus-character";

export interface RenderedAvatarPng {
  base64: string;
  source: { system: string; data: unknown } | null;
}

export async function renderStoredAvatarPng(stored: StoredAvatar, px = AVATAR_PNG_SIZE): Promise<RenderedAvatarPng> {
  if (stored.kind === "character") {
    const character = parseCharacter(stored.definition);
    if (!character) throw new Error(t("Avatar tanımı geçersiz"));
    return { base64: await canvasPngBase64(paintCharacter(character, px)), source: { system: CHARACTER_SYSTEM, data: stored.definition } };
  }
  return { base64: await renderImagePng(stored.dataUrl, px), source: null };
}

export async function renderAvatarUpload(stored: StoredAvatar): Promise<AgentAvatarUpload> {
  const rendered = await renderStoredAvatarPng(stored);
  return { image: { mime: "image/png", base64: rendered.base64 }, source: rendered.source };
}

async function renderImagePng(dataUrl: string, px: number): Promise<string> {
  if (!/^data:image\/(?:png|jpeg|webp);base64,/.test(dataUrl)) throw new Error(t("Avatar görseli geçerli bir PNG, JPG veya WebP değil"));
  const image = await loadImage(dataUrl);
  const width = image.naturalWidth;
  const height = image.naturalHeight;
  if (!width || !height) throw new Error(t("Avatar görseli okunamadı"));
  // Center crop to a square, then scale to px.
  const side = Math.min(width, height);
  const canvas = createCanvas(px);
  const context = context2d(canvas);
  context.imageSmoothingEnabled = true;
  context.imageSmoothingQuality = "high";
  context.drawImage(image, (width - side) / 2, (height - side) / 2, side, side, 0, 0, px, px);
  return canvasPngBase64(canvas);
}

function loadImage(src: string): Promise<HTMLImageElement> {
  return new Promise((resolve, reject) => {
    const image = new Image();
    image.onload = () => resolve(image);
    image.onerror = () => reject(new Error(t("Avatar görseli yüklenemedi")));
    image.src = src;
  });
}

function createCanvas(px: number): HTMLCanvasElement {
  const canvas = document.createElement("canvas");
  canvas.width = px;
  canvas.height = px;
  return canvas;
}

function context2d(canvas: HTMLCanvasElement): CanvasRenderingContext2D {
  const context = canvas.getContext("2d");
  if (!context) throw new Error(t("Canvas kullanılamıyor"));
  return context;
}

async function canvasPngBase64(canvas: HTMLCanvasElement): Promise<string> {
  const blob = await new Promise<Blob>((resolve, reject) => {
    canvas.toBlob((result) => result ? resolve(result) : reject(new Error(t("Avatar PNG üretilemedi"))), "image/png");
  });
  return bytesToBase64(new Uint8Array(await blob.arrayBuffer()));
}

function bytesToBase64(bytes: Uint8Array): string {
  let binary = "";
  for (let index = 0; index < bytes.length; index += 0x8000) {
    binary += String.fromCharCode(...bytes.subarray(index, index + 0x8000));
  }
  return btoa(binary);
}
