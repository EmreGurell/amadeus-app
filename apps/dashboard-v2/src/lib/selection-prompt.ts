import { locale, t } from "@amadeus/chat-core/i18n";
// The message a selection action sends: an instruction and the selected text as a Markdown quote.

export type SelectionActionId = "explain" | "improve" | "shorten" | "tone" | "grammar";

// The same limit the transcript applies to a subagent's post ("Mesaj 4.000 karakterde kısaltıldı"): past it a quote
// stops being "this part" of a reply and only repeats the reply into the context.
export const SELECTION_QUOTE_LIMIT = 4_000;

// Shorter selections (a stray click, a single character or whitespace) offer no actions.
export const SELECTION_MIN_CHARACTERS = 2;

const LEADS: Record<SelectionActionId, string> = {
  explain: t("Şu bölümü açıkla:"),
  improve: t("Şu bölümü iyileştir:"),
  shorten: t("Şu bölümü kısalt:"),
  tone: t("Şu bölümün tonunu değiştir:"),
  grammar: t("Şu bölümün dil bilgisini düzelt:"),
};

export function isUsableSelection(text: string): boolean {
  return [...text.trim()].length >= SELECTION_MIN_CHARACTERS;
}

export function quoteSelection(text: string): string {
  const normalized = text.replace(/\r\n?/gu, "\n").replace(/ /gu, " ").trim();
  const characters = [...normalized];
  const truncated = characters.length > SELECTION_QUOTE_LIMIT;
  const body = truncated ? `${characters.slice(0, SELECTION_QUOTE_LIMIT).join("").trimEnd()}…` : normalized;
  const quote = body.split("\n").map((line) => line.trim() ? `> ${line}` : ">").join("\n");
  return truncated
    ? t("{quote}\n\n(Alıntı {SELECTIONQUOTELIMIT} karakterde kesildi.)", { quote, SELECTIONQUOTELIMIT: SELECTION_QUOTE_LIMIT.toLocaleString(locale()) })
    : quote;
}

// A preset action, or the reader's own instruction (`instruction`, used when `action` is null).
export function selectionPrompt(action: SelectionActionId | null, text: string, instruction = ""): string {
  const lead = action ? LEADS[action] : instruction.trim();
  return `${lead}\n\n${quoteSelection(text)}`;
}
