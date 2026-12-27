import { tKey, tServer } from "@amadeus/chat-core/i18n";
// A sub-agent's `result` room message is "Sonuç verildi\n<json>" (gateway room/result.go).
// Turn it into markdown so the JSON lands in the regular code block; other text stays as is.
const HEADER = tKey("Sonuç verildi");

export function roomResultMarkdown(content: string): string {
  const newline = content.indexOf("\n");
  if (newline < 0 || content.slice(0, newline).trim() !== HEADER) return content;
  const body = content.slice(newline + 1).trim();
  if (!body) return tServer(HEADER);
  const fence = body.includes("```") ? "~~~~" : "```";
  return `${tServer(HEADER)}\n\n${fence}json\n${body}\n${fence}`;
}
