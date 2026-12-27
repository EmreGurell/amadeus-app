import { t } from "@amadeus/chat-core/i18n";
// What a Gmail connector call asks for, in plain words, for its approval card. Anything that is not exactly the
// expected call gives null, and the general card (with the raw input) is shown instead.
// gmail_send_new (14 characters) fits the alias budget whole, so unlike a long name it never arrives cut with a hash.
const GMAIL_TOOL = /^(?:mcp__amadeus__)?ext_[0-9a-f]{24}_gmail_(send_reply|send_new|trash_senders|untrash)$/;

const SEND_NEW_KEYS = ["to", "subject", "body", "attachments", "inline_images"];

export interface MailApproval {
  title: string;
  text: string;
}

function record(value: unknown): Record<string, unknown> | null {
  return value && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : null;
}

const isCount = (value: unknown): value is number => typeof value === "number" && Number.isInteger(value) && value > 0;

// A missing list is an empty one; anything else that is not a list of strings is a wrong shape (null).
function nameList(value: unknown): string[] | null {
  if (value === undefined) return [];
  return Array.isArray(value) && value.every((item) => typeof item === "string") ? value as string[] : null;
}

function sendNewApproval(input: Record<string, unknown>): MailApproval | null {
  // An unknown field (a Cc, say) is something the card could not show, so the general card with the raw input takes over.
  if (Object.keys(input).some((key) => !SEND_NEW_KEYS.includes(key))) return null;
  if (typeof input.to !== "string" || typeof input.subject !== "string" || typeof input.body !== "string") return null;
  const attachments = nameList(input.attachments);
  const pictures = nameList(input.inline_images);
  if (!attachments || !pictures) return null;
  const lines = [t("Kime: {to}", { to: input.to }), t("Konu: {subject}", { subject: input.subject })];
  if (attachments.length > 0) lines.push(t("Ekler: {names}", { names: attachments.join(", ") }));
  if (pictures.length > 0) lines.push(t("Mail içindeki görseller: {pictures}", { pictures: pictures.join(", ") }));
  return { title: t("Bu mail gönderilsin mi?"), text: `${lines.join("\n")}\n\n${input.body}` };
}

export function mailApproval(tool: string | undefined, rawInput: unknown): MailApproval | null {
  const kind = GMAIL_TOOL.exec(tool ?? "")?.[1];
  const input = record(rawInput);
  if (!kind || !input) return null;
  if (kind === "send_reply") {
    if (typeof input.to !== "string" || typeof input.body !== "string") return null;
    return { title: t("Bu yanıt gönderilsin mi?"), text: `${t("Kime: {to}", { to: input.to })}\n\n${input.body}` };
  }
  if (kind === "send_new") return sendNewApproval(input);
  if (kind === "untrash") {
    if (!Array.isArray(input.message_ids) || input.message_ids.length === 0) return null;
    return { title: t("{messageidsLength} mail çöp kutusundan geri alınsın mı?", { messageidsLength: input.message_ids.length }), text: t("Mailler eski yerine döner.") };
  }
  if (!Array.isArray(input.senders) || input.senders.length === 0) return null;
  const senders: { email: string; count: number }[] = [];
  for (const raw of input.senders) {
    const sender = record(raw);
    if (!sender || typeof sender.email !== "string" || !isCount(sender.expected_count)) return null;
    senders.push({ email: sender.email, count: sender.expected_count });
  }
  const total = senders.reduce((sum, sender) => sum + sender.count, 0);
  return {
    title: t("{total} mail çöp kutusuna taşınsın mı?", { total }),
    text: senders.map((sender) => t("{email} · {count} mail", { email: sender.email, count: sender.count })).join("\n"),
  };
}
