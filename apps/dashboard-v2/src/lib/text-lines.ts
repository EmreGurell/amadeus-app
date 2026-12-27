// Line splitting shared by the code listings and diffs. "\r\n", a lone "\r" and "\n" all end a line, so a CRLF
// file does not leave "\r" in its lines (under `white-space: pre-wrap` that is an extra break and shifts numbers).

export type LineEnding = "" | "\n" | "\r\n" | "\r";

export interface EndedLine { text: string; eol: LineEnding }

const LINE_BREAK = /\r\n|\r|\n/g;

/** The text's lines without their endings. */
export function splitLines(text: string): string[] {
  return text.split(/\r\n|\r|\n/);
}

/** The text's lines with the ending each one had ("" for the last line). */
export function splitLinesWithEndings(text: string): EndedLine[] {
  const lines: EndedLine[] = [];
  let start = 0;
  for (const match of text.matchAll(LINE_BREAK)) {
    lines.push({ text: text.slice(start, match.index), eol: match[0] as LineEnding });
    start = match.index + match[0].length;
  }
  lines.push({ text: text.slice(start), eol: "" });
  return lines;
}

/** Visible marks for a line ending, shown only where endings differ (a CRLF ↔ LF change). */
export const LINE_ENDING_MARK: Record<LineEnding, string> = { "": "", "\n": "␊", "\r\n": "␍␊", "\r": "␍" };
