import { invoke } from "@tauri-apps/api/core";
import { apiJsonCancellable, onGatewayReady } from "@/lib/api";
import type { ChatTarget } from "@/components/app/model-picker";
import { waitForChatPreflight } from "@/lib/chat-session-context.mjs";
import { saveToDownloads } from "@/lib/desktop-bridge";
import { retryGatewayRequest } from "@/lib/gateway-retry.mjs";
import type { AttachmentCapabilities, AttachmentKind, AttachmentMetadata } from "@/lib/attachment-state.mjs";
import {
  AttachmentUploadError,
  attachmentContentDisposition,
  normalizeAttachmentUploadError,
  shouldRetryAttachmentUpload,
} from "@/lib/attachment-upload.mjs";
import { isWindows } from "@/lib/platform";
import { t } from "@amadeus/chat-core/i18n";

interface ApiResponse { status: number; body: string }
export interface AttachmentOpenResult { status: number; path: string | null; message: string | null }

// agentModel is the model an agent target's chat runs (H3.6b): a native agent's image support depends on it, so it
// goes with the question and is part of the answer's key. A bridge agent's question stays agent_id alone.
export function attachmentCapabilitiesPath(target: ChatTarget | null | undefined, agentId?: string | null,
  agentModel?: string | null): string | null {
  const query = new URLSearchParams();
  const agent = agentId || (target?.kind === "agent" ? target.agent.id : null);
  if (agent) {
    query.set("agent_id", agent);
    if (agentModel) query.set("model", agentModel);
  } else if (target?.kind === "brand") {
    query.set("brand", target.brand);
    if (target.accountId) query.set("account_id", target.accountId);
    if (target.model) query.set("model", target.model);
  } else return null;
  return `/v1/chat/attachment-capabilities?${query.toString()}`;
}

// apiJsonCancellable takes (timeoutMs, target) after the body; none for this Mac.
function cancellableTail(target: string | undefined): [timeoutMs?: number, target?: string] {
  return target ? [undefined, target] : [];
}

export function fetchAttachmentCapabilities(path: string, options: {
  signal?: AbortSignal;
  onWaiting?: (error: unknown) => void;
  // The server whose gateway answers; omitted, this Mac's.
  target?: string;
} = {}): Promise<AttachmentCapabilities> {
  const { signal, onWaiting, target } = options;
  return retryGatewayRequest(() => {
    const request = apiJsonCancellable<AttachmentCapabilities>("gateway", "GET", path, undefined, ...cancellableTail(target));
    return waitForChatPreflight(request.promise, signal, request.cancel);
  }, { onGatewayReady, onWaiting, signal });
}

function fileContentType(name: string, kind: AttachmentKind): string {
  if (kind === "pdf") return "application/pdf";
  if (kind === "text") return "text/plain; charset=utf-8";
  const extension = name.toLowerCase().split(".").at(-1);
  return extension === "jpg" || extension === "jpeg" ? "image/jpeg"
    : extension === "webp" ? "image/webp" : extension === "gif" ? "image/gif" : "image/png";
}

function responseMessage(body: string): string {
  try {
    const value = JSON.parse(body) as { error?: unknown; message?: unknown };
    if (typeof value.error === "string") return value.error;
    if (typeof value.message === "string") return value.message;
  } catch (error) {
    console.warn("Ek yanıtı JSON olarak okunamadı:", error);
  }
  return body || t("İstek başarısız oldu.");
}

export async function uploadAttachment(file: File, kind: AttachmentKind, options: {
  signal?: AbortSignal;
  onWaiting?: (error: unknown) => void;
} = {}): Promise<AttachmentMetadata> {
  const body = new Uint8Array(await file.arrayBuffer());
  return retryGatewayRequest(async () => {
    let response: ApiResponse;
    try {
      response = await invoke<ApiResponse>("attachment_upload", body, {
        headers: { "content-type": fileContentType(file.name, kind),
          "content-disposition": attachmentContentDisposition(file.name) },
      });
    } catch (error) {
      throw normalizeAttachmentUploadError(error);
    }
    if (response.status < 200 || response.status >= 300) {
      throw new AttachmentUploadError("http", `HTTP ${response.status}: ${responseMessage(response.body)}`, response.status);
    }
    return JSON.parse(response.body) as AttachmentMetadata;
  }, { onGatewayReady, onWaiting: options.onWaiting, signal: options.signal,
    shouldRetry: shouldRetryAttachmentUpload });
}

// `target` is the server the attachment lives on; omitted (or "local"), this Mac.
const targetArg = (target: string | undefined) => target && target !== "local" ? { target } : {};

export function deleteAttachment(id: string, target?: string): Promise<void> {
  return invoke<void>("attachment_delete", { id, ...targetArg(target) });
}

export function openAttachment(id: string, name: string, target?: string): Promise<AttachmentOpenResult> {
  return invoke<AttachmentOpenResult>("attachment_open", { id, name, ...targetArg(target) });
}

export function checkAttachment(id: string, target?: string): Promise<AttachmentOpenResult> {
  return invoke<AttachmentOpenResult>("attachment_status", { id, ...targetArg(target) });
}

// The attachment's content and the gateway's status: 200, or why there is no content.
export async function readAttachment(id: string, target?: string, signal?: AbortSignal): Promise<{ status: number; bytes?: Uint8Array }> {
  const source = attachmentPreviewUrl(id, target);
  if (!source) throw new Error(t("Geçersiz ek kimliği"));
  const response = await (signal ? fetch(source, { signal }) : fetch(source));
  if (!response.ok) return { status: response.status };
  return { status: 200, bytes: new Uint8Array(await response.arrayBuffer()) };
}

// Saves the attachment into ~/Downloads and answers the gateway's status: 200, or why there was nothing to save. `saved`
// is the name the file got there, which is a numbered one when the name was taken.
export async function downloadAttachment(id: string, name: string, target?: string): Promise<{ status: number; saved?: string }> {
  const { status, bytes } = await readAttachment(id, target);
  if (!bytes) return { status };
  const path = await saveToDownloads(bytes, name);
  return { status, saved: path.split(/[/\\]/).at(-1) };
}

// The app's own address of an attachment: its Rust side reads the file from the gateway with the app's credentials.
// WebView2 knows no addresses of an app's own; Tauri answers http://<scheme>.localhost there instead.
export function attachmentPreviewUrl(id: string, target?: string): string | null {
  if (!/^[A-Za-z0-9_-]{32}$/.test(id)) return null;
  const query = target && target !== "local" ? `?target=${encodeURIComponent(target)}` : "";
  return `${isWindows() ? "http://amadeus-attachment.localhost" : "amadeus-attachment://localhost"}/${id}${query}`;
}
