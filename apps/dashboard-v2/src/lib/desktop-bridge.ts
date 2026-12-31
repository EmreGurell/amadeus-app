import { invoke } from "@tauri-apps/api/core";
import { t } from "@amadeus/chat-core/i18n";

const MAX_DOWNLOAD_BYTES = 50 * 1024 * 1024;

// `chat` is the session a click on the notification opens.
export async function notifySubagentApproval(agentName: string, toolName: string, chat?: number): Promise<void> {
  if (!("__TAURI_INTERNALS__" in window)) return;
  await invoke<void>("notify_subagent_approval", { message: t("{agentName} izin bekliyor: {toolName}", { agentName, toolName }), chat });
}

// False when the main process already showed this id (another window reported it first).
export async function notifyAgentNotice(id: string, title: string, message: string, chat?: number): Promise<boolean> {
  if (!("__TAURI_INTERNALS__" in window)) return false;
  return invoke<boolean>("notify_agent_notice", { id, title, message, chat });
}

// "unasked": macOS has not put its question yet. "unavailable": not an installed app, or a system without notifications.
export type NotificationAccess = "allowed" | "denied" | "unasked" | "unavailable";

export async function notificationAccess(ask = false): Promise<NotificationAccess> {
  if (!("__TAURI_INTERNALS__" in window)) return "unavailable";
  return invoke<NotificationAccess>("notification_access", { ask });
}

// The chat of the notification clicked last, once.
export async function takeNotificationChat(): Promise<number | null> {
  return invoke<number | null>("notification_take_chat");
}

export async function openNotificationSettings(): Promise<void> {
  if (!("__TAURI_INTERNALS__" in window)) return;
  await invoke<void>("notification_settings_open");
}

export async function setSubagentApprovalBadge(count: number): Promise<void> {
  if (!("__TAURI_INTERNALS__" in window)) return;
  await invoke<void>("set_subagent_approval_badge", { count });
}

function isHexDigit(code: number): boolean {
  return (
    (code >= 0x30 && code <= 0x39) ||
    (code >= 0x41 && code <= 0x46) ||
    (code >= 0x61 && code <= 0x66)
  );
}

function estimateDataUrlSize(href: string): number | undefined {
  const commaIndex = href.indexOf(",");
  if (commaIndex < 0) return undefined;

  const metadata = href.slice(5, commaIndex);
  const payloadStart = commaIndex + 1;
  if (metadata.toLowerCase().endsWith(";base64")) {
    const payloadLength = href.length - payloadStart;
    const padding =
      (href.endsWith("=") ? 1 : 0) +
      (href.endsWith("==") ? 1 : 0);
    return Math.floor((payloadLength * 3) / 4) - padding;
  }

  let decodedLength = 0;
  for (let index = payloadStart; index < href.length; index += 1) {
    const code = href.charCodeAt(index);
    if (
      code === 0x25 &&
      index + 2 < href.length &&
      isHexDigit(href.charCodeAt(index + 1)) &&
      isHexDigit(href.charCodeAt(index + 2))
    ) {
      decodedLength += 1;
      index += 2;
    } else if (
      code >= 0xd800 &&
      code <= 0xdbff &&
      index + 1 < href.length &&
      href.charCodeAt(index + 1) >= 0xdc00 &&
      href.charCodeAt(index + 1) <= 0xdfff
    ) {
      decodedLength += 4;
      index += 1;
    } else if (code <= 0x7f) {
      decodedLength += 1;
    } else if (code <= 0x7ff) {
      decodedLength += 2;
    } else {
      decodedLength += 3;
    }

    if (decodedLength > MAX_DOWNLOAD_BYTES) return decodedLength;
  }
  return decodedLength;
}

async function writeClipboardText(text: string, nativeWriteText?: (text: string) => Promise<void>): Promise<void> {
  if (nativeWriteText) {
    try {
      await nativeWriteText(text);
      return;
    } catch {
      await invoke<void>("clipboard_write_text", { text });
      return;
    }
  }

  await invoke<void>("clipboard_write_text", { text });
}

// Writes the bytes into ~/Downloads, under a numbered name when the name is taken. Answers the path.
export function saveToDownloads(bytes: Uint8Array, fileName: string): Promise<string> {
  return invoke<string>("save_download", bytes, { headers: { "x-amadeus-file-name": encodeURIComponent(fileName) } });
}

async function saveDownload(anchor: HTMLAnchorElement, href: string, blob?: Blob): Promise<void> {
  try {
    if (blob && blob.size > MAX_DOWNLOAD_BYTES) {
      console.error(
        `[desktop-download] Dosya 50 MB indirme sınırını aşıyor (${blob.size} bayt; sınır ${MAX_DOWNLOAD_BYTES} bayt).`,
      );
      return;
    }

    const estimatedDataUrlSize = /^data:/i.test(href) ? estimateDataUrlSize(href) : undefined;
    if (estimatedDataUrlSize !== undefined && estimatedDataUrlSize > MAX_DOWNLOAD_BYTES) {
      console.error(
        `[desktop-download] Dosya 50 MB indirme sınırını aşıyor (tahmini ${estimatedDataUrlSize} bayt; sınır ${MAX_DOWNLOAD_BYTES} bayt).`,
      );
      return;
    }

    let buffer: ArrayBuffer;
    if (blob) {
      buffer = await blob.arrayBuffer();
    } else {
      const response = await fetch(href);
      if (!response.ok) {
        throw new Error(t("İndirme verisi alınamadı (HTTP {status})", { status: response.status }));
      }
      buffer = await response.arrayBuffer();
    }
    const bytes = new Uint8Array(buffer);
    const path = await saveToDownloads(bytes, anchor.download);
    console.info("[desktop-download] Dosya kaydedildi:", path);
  } catch (error) {
    console.error("[desktop-download] Dosya kaydedilemedi:", error);
  }
}

export function installDesktopBridge(): void {
  if (!("__TAURI_INTERNALS__" in window)) return;

  // Streamdown revokes blob URLs right after click(), before an async fetch can read them.
  const rememberedBlobs = new Map<string, Blob>();
  const maxRememberedBlobs = 50;
  const originalCreateObjectURL = URL.createObjectURL.bind(URL);
  const originalRevokeObjectURL = URL.revokeObjectURL.bind(URL);

  URL.createObjectURL = (object: Blob | MediaSource): string => {
    const url = originalCreateObjectURL(object);
    if (object instanceof Blob) {
      rememberedBlobs.set(url, object);
      if (rememberedBlobs.size > maxRememberedBlobs) {
        const oldestUrl = rememberedBlobs.keys().next().value;
        if (oldestUrl) rememberedBlobs.delete(oldestUrl);
      }
    }
    return url;
  };

  URL.revokeObjectURL = (url: string): void => {
    rememberedBlobs.delete(url);
    originalRevokeObjectURL(url);
  };

  const clipboard = navigator.clipboard;
  const nativeWriteText = clipboard?.writeText?.bind(clipboard);
  const writeText = (text: string) => writeClipboardText(text, nativeWriteText);

  if (clipboard) {
    Object.defineProperty(clipboard, "writeText", {
      configurable: true,
      value: writeText,
    });
  } else {
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });
  }

  document.addEventListener(
    "click",
    (event) => {
      const target = event.target;
      if (!(target instanceof Element)) return;

      const anchor = target.closest<HTMLAnchorElement>("a[download]");
      if (!anchor) return;

      const href = anchor.getAttribute("href");
      if (!href || !/^(?:blob:|data:)/i.test(href)) return;

      const isBlobUrl = /^blob:/i.test(href);
      const blob = isBlobUrl ? rememberedBlobs.get(href) : undefined;
      event.preventDefault();
      if (isBlobUrl && !blob) {
        console.error("[desktop-download] Blob URL eşlemesi bulunamadı:", href);
        return;
      }

      void saveDownload(anchor, href, blob);
    },
    true,
  );
}
