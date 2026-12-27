import { t } from "@amadeus/chat-core/i18n";
import { automationResultsText, isAutomationResult, recentAutomationResults } from "@amadeus/chat-core/automation-results";
import { MAX_CHAT_ATTACHMENTS } from "./attachment-state.mjs";

export const MAX_CONTEXT_CHARS = 12_000;

const TOOL_ARGUMENT_FIELDS = ["command", "file_path", "path", "url", "query", "pattern"];
const MAX_TOOL_RESULT_CHARS = 300;

function singleLine(value) {
  return value.replace(/\s+/g, " ").trim();
}

function primaryToolArgument(input) {
  if (!input || typeof input !== "object" || Array.isArray(input)) return "";
  const fields = input;
  for (const field of TOOL_ARGUMENT_FIELDS) {
    const value = fields[field];
    if (typeof value === "string" && value.trim()) return singleLine(value);
  }
  return "";
}

function toolContextLine(item) {
  const tool = item.tool || "Araç";
  const argument = primaryToolArgument(item.input);
  const invocation = `Araç: ${tool}${argument ? ` ${argument}` : ""}`;
  const result = item.output === undefined ? undefined
    : singleLine(item.output.slice(0, MAX_TOOL_RESULT_CHARS))
      + (item.output.length > MAX_TOOL_RESULT_CHARS ? "…" : "");
  if (item.isError) return `${invocation} → Hata: ${result ?? ""}`;
  if (result !== undefined) return `${invocation} → ${result}`;
  return invocation;
}

function contextHistory(previousItems) {
  // An automation's result is data the model read as such, not something it said: it goes in framed, the same way as
  // at the head of a message, and only the latest few of them (older ones are left out, as there).
  const recentResults = new Set(recentAutomationResults(previousItems));
  return previousItems
    .filter((item) => item.kind === "user" || item.kind === "room_update"
      || item.kind === "text" || item.kind === "tool")
    .map((item) => {
      if (item.kind === "user") return `Kullanıcı: ${item.text ?? ""}`;
      if (item.kind === "text" && isAutomationResult(item)) return recentResults.has(item) ? automationResultsText([item]) : "";
      if (item.kind === "text") return `Asistan: ${item.text ?? ""}`;
      if (item.kind === "tool") return toolContextLine(item);
      const input = item.input;
      if (input && typeof input === "object" && !Array.isArray(input)
        && "messages" in input && Array.isArray(input.messages)) {
        const updates = input.messages.flatMap((message) => {
          if (!message || typeof message !== "object" || Array.isArray(message)) return [];
          const fields = message;
          if (typeof fields.content !== "string") return [];
          const agent = typeof fields.agent_id === "string" ? fields.agent_id : "Yardımcı bot";
          return [`[Yardımcı bot güncellemesi] [${agent}] ${fields.content}`];
        });
        if (updates.length > 0) return updates.join("\n");
      }
      return `[Yardımcı bot güncellemesi] ${item.text ?? ""}`;
    })
    .filter((line) => line !== "")
    .join("\n");
}

// Whether the history a forked chat starts from is longer than what the first turn carries (the newest
// MAX_CONTEXT_CHARS; the oldest part drops out of the model's context while it stays on screen).
export function contextTruncation(previousItems) {
  const total = contextHistory(previousItems).length;
  return { truncated: total > MAX_CONTEXT_CHARS, kept: Math.min(total, MAX_CONTEXT_CHARS), total };
}

export function contextPrompt(prompt, previousItems, attachmentNotes = []) {
  const history = contextHistory(previousItems).slice(-MAX_CONTEXT_CHARS);
  const sections = [
    history ? `Önceki konuşma:\n${history}` : null,
    attachmentNotes.length > 0 ? `Önceki mesaj ekleri:\n${attachmentNotes.map((note) => `- ${note}`).join("\n")}` : null,
  ].filter(Boolean);
  return sections.length > 0 ? `${sections.join("\n\n")}\n\nYeni mesaj: ${prompt}` : prompt;
}

export function contextAttachmentCandidates(previousItems, currentAttachments = []) {
  const seen = new Set(currentAttachments.flatMap((attachment) =>
    typeof attachment?.id === "string" && attachment.id ? [attachment.id] : []));
  const candidates = [];
  for (let index = previousItems.length - 1; index >= 0; index -= 1) {
    const item = previousItems[index];
    if (item.kind !== "user" || !Array.isArray(item.attachments)) continue;
    for (const attachment of item.attachments) {
      if (!attachment || typeof attachment.id !== "string" || !attachment.id || seen.has(attachment.id)) continue;
      seen.add(attachment.id);
      candidates.push(attachment);
    }
  }
  return candidates;
}

export async function checkContextAttachmentAvailability(previousAttachments, currentAttachments, {
  checkAttachment, ollama = false, capabilities = null, onUnknown = () => {}, signal,
} = {}) {
  const currentIds = new Set(currentAttachments.flatMap((attachment) =>
    typeof attachment?.id === "string" && attachment.id ? [attachment.id] : []));
  let remainingSlots = Math.max(0, MAX_CHAT_ATTACHMENTS - currentIds.size);
  const availability = new Map();
  for (const attachment of previousAttachments) {
    if (remainingSlots === 0) break;
    // A kind the target's capabilities close (any target, H3.6a) is not offered again; without an answer only
    // Ollama keeps to text.
    if ((ollama && capabilities === null && attachment.kind !== "text")
      || capabilities?.[attachment.kind] === false) continue;
    try {
      const result = await waitForChatPreflight(checkAttachment(attachment.id), signal);
      const status = result.status === 200 ? "available" : result.status === 404 ? "missing" : "unknown";
      availability.set(attachment.id, status);
      if (status === "available") remainingSlots -= 1;
      else if (status === "unknown") onUnknown(attachment, result.message);
    } catch (error) {
      if (signal?.aborted) throw error;
      availability.set(attachment.id, "unknown");
      onUnknown(attachment, error);
    }
  }
  return availability;
}

export function waitForChatPreflight(promise, signal, cancel) {
  if (!signal) return promise;
  const cancelRequest = () => {
    if (!cancel) return;
    try {
      void Promise.resolve(cancel()).catch((error) => console.warn("Ön kontrol isteği iptal edilemedi:", error));
    } catch (error) {
      console.warn("Ön kontrol isteği iptal edilemedi:", error);
    }
  };
  if (signal.aborted) {
    cancelRequest();
    return Promise.reject(signal.reason ?? new Error(t("Ön kontrol iptal edildi.")));
  }
  let onAbort;
  const aborted = new Promise((_, reject) => {
    onAbort = () => {
      cancelRequest();
      reject(signal.reason ?? new Error(t("Ön kontrol iptal edildi.")));
    };
    signal.addEventListener("abort", onAbort, { once: true });
  });
  return Promise.race([promise, aborted]).finally(() => signal.removeEventListener("abort", onAbort));
}

function attachmentNote(attachment, message) {
  return `Önceki mesajdaki ${attachment.name || "adsız dosya"} eki ${message}.`;
}

export function planContextAttachments(currentAttachments, previousAttachments, {
  availability = new Map(), capabilities = null, ollama = false,
} = {}) {
  const ids = [];
  const notes = [];
  const seen = new Set();
  for (const attachment of currentAttachments) {
    if (!attachment?.id || seen.has(attachment.id)) continue;
    if (ids.length >= MAX_CHAT_ATTACHMENTS) throw new Error(t("Bir mesaj en fazla {n} dosya içerebilir.", { n: MAX_CHAT_ATTACHMENTS }));
    seen.add(attachment.id);
    ids.push(attachment.id);
  }
  for (const attachment of previousAttachments) {
    if (!attachment?.id || seen.has(attachment.id)) continue;
    seen.add(attachment.id);
    if (ids.length >= MAX_CHAT_ATTACHMENTS) {
      notes.push(attachmentNote(attachment, "bağlama sığmadı"));
      continue;
    }
    if (ollama && capabilities === null && attachment.kind !== "text") {
      notes.push(attachmentNote(attachment, "tür desteği doğrulanamadığı için bağlama alınmadı"));
      continue;
    }
    if (capabilities?.[attachment.kind] === false) {
      notes.push(attachmentNote(attachment, ollama
        ? "bu Ollama hedefinde desteklenmediği için bağlama alınmadı"
        : "bu hedefte desteklenmediği için bağlama alınmadı"));
      continue;
    }
    const status = availability.get(attachment.id) ?? "unknown";
    if (status === "missing") {
      notes.push(attachmentNote(attachment, "için dosya artık yok"));
      continue;
    }
    if (status !== "available") {
      notes.push(attachmentNote(attachment, "doğrulanamadığı için bağlama alınmadı"));
      continue;
    }
    ids.push(attachment.id);
  }
  return { ids, notes };
}
