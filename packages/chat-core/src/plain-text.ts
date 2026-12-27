import { t } from "./i18n.ts";
// Text that did not come from the app (a model's words, a file's name) on its way to a label or a notification.

// Unicode's format characters (\p{Cf}: bidi overrides and isolates, zero width, tags), which can make a text read as
// something else. Listed, as not every engine a client runs on knows \p{}; plain-text.test.ts checks the list.
const FORMAT_CHARACTERS = new RegExp("[\\u{AD}\\u{600}-\\u{605}\\u{61C}\\u{6DD}\\u{70F}\\u{890}\\u{891}\\u{8E2}\\u{180E}"
  + "\\u{200B}-\\u{200F}\\u{202A}-\\u{202E}\\u{2060}-\\u{2064}\\u{2066}-\\u{206F}\\u{FEFF}\\u{FFF9}-\\u{FFFB}\\u{110BD}\\u{110CD}"
  + "\\u{13430}-\\u{1343F}\\u{1BCA0}-\\u{1BCA3}\\u{1D173}-\\u{1D17A}\\u{E0001}\\u{E0020}-\\u{E007F}]", "gu");
// Control characters separate, like white space.
const SEPARATORS = new RegExp("[\\s\\u{0}-\\u{1F}\\u{7F}-\\u{9F}]+", "gu");

// The value as one line without invisible characters, at most `limit` characters; empty when it is not a string.
export function oneLine(value: unknown, limit = Infinity): string {
  const text = (typeof value === "string" ? value : "").replace(FORMAT_CHARACTERS, "").replace(SEPARATORS, " ").trim();
  const characters = [...text];
  return characters.length > limit ? `${characters.slice(0, limit - 1).join("")}…` : text;
}

const NAME_END_CHARACTERS = 14;

// A file's name for a label. A long one is cut in the middle: its end holds the type.
export function fileNameLine(value: unknown, limit = 48): string {
  const name = oneLine(value) || t("dosya");
  const characters = [...name];
  if (characters.length <= limit) return name;
  return `${characters.slice(0, limit - NAME_END_CHARACTERS - 1).join("")}…${characters.slice(-NAME_END_CHARACTERS).join("")}`;
}
