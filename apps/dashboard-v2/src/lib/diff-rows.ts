import type { CodePiece, DiffRow } from "@/components/beautiful-ui/code-block";

// Rows for the Beautiful UI code block's Diff view, from the app's two diff sources: the edit excerpt lines of
// message-parts (createLineDiff: "+ ", "- ", "  " markers and "…" notices) and a git unified diff (review page).

const WORD = /[\p{L}\p{N}_$]/u;

function piecesFor(text: string): CodePiece[] {
  return [{ text }];
}

// A replaced line pair keeps its shared start and end; the changed middle, widened to whole words, gets the
// word-level tint. A pair that shares too little (under a third of the longer line) stays a plain row pair.
function wordPieces(before: string, after: string): [CodePiece[], CodePiece[]] | null {
  const limit = Math.min(before.length, after.length);
  let prefix = 0;
  while (prefix < limit && before[prefix] === after[prefix]) prefix += 1;
  let suffix = 0;
  while (suffix < limit - prefix && before[before.length - 1 - suffix] === after[after.length - 1 - suffix]) suffix += 1;
  while (prefix > 0 && WORD.test(before[prefix - 1]!) && (WORD.test(before[prefix] ?? "") || WORD.test(after[prefix] ?? ""))) prefix -= 1;
  while (suffix > 0 && WORD.test(before[before.length - suffix]!)
    && (WORD.test(before[before.length - suffix - 1] ?? "") || WORD.test(after[after.length - suffix - 1] ?? ""))) suffix -= 1;
  const shared = prefix + suffix;
  if (shared === 0 || shared * 3 < Math.max(before.length, after.length)) return null;
  const split = (text: string, change: "add" | "del"): CodePiece[] => {
    const middle = text.slice(prefix, text.length - suffix);
    return [
      ...(prefix > 0 ? [{ text: text.slice(0, prefix) }] : []),
      ...(middle ? [{ text: middle, change }] : []),
      ...(suffix > 0 ? [{ text: text.slice(text.length - suffix) }] : []),
    ];
  };
  return [split(before, "del"), split(after, "add")];
}

/** Pairs each run of removed lines with the added run right after it and marks the changed words. */
export function withWordChanges(rows: DiffRow[]): DiffRow[] {
  const result = rows.map((row) => ({ ...row }));
  let index = 0;
  while (index < result.length) {
    if (result[index]!.type !== "del") { index += 1; continue; }
    const delStart = index;
    while (index < result.length && result[index]!.type === "del") index += 1;
    const addStart = index;
    while (index < result.length && result[index]!.type === "add") index += 1;
    const pairs = Math.min(addStart - delStart, index - addStart);
    for (let offset = 0; offset < pairs; offset += 1) {
      const del = result[delStart + offset]!;
      const add = result[addStart + offset]!;
      const pieces = wordPieces(del.pieces.map((p) => p.text).join(""), add.pieces.map((p) => p.text).join(""));
      if (!pieces) continue;
      del.pieces = pieces[0];
      add.pieces = pieces[1];
    }
  }
  return result;
}

/** Rows from createLineDiff / truncateLineDiff lines. An excerpt has no file line numbers, so none are given. */
export function excerptDiffRows(lines: string[]): DiffRow[] {
  return withWordChanges(lines.map((line): DiffRow => {
    if (line.startsWith("+ ")) return { old: null, cur: null, type: "add", pieces: piecesFor(line.slice(2)) };
    if (line.startsWith("- ")) return { old: null, cur: null, type: "del", pieces: piecesFor(line.slice(2)) };
    if (line.startsWith("  …") || line.startsWith("…")) return { old: null, cur: null, type: "meta", pieces: piecesFor(line.trimStart()) };
    if (line.startsWith("  ")) return { old: null, cur: null, type: "ctx", pieces: piecesFor(line.slice(2)) };
    return { old: null, cur: null, type: "meta", pieces: piecesFor(line) };
  }));
}

export interface UnifiedDiffFile {
  path: string;
  rows: DiffRow[];
  add: number;
  del: number;
  /** The file's part of the original text, for Copy. */
  text: string;
}

/** Splits a git unified diff into files with real line numbers. Text without a `diff --git` header yields none. */
export function parseUnifiedDiff(text: string): UnifiedDiffFile[] {
  const files: UnifiedDiffFile[] = [];
  let current: UnifiedDiffFile | null = null;
  let source: string[] = [];
  let inHunk = false;
  let oldLine = 0;
  let newLine = 0;
  // Rows whose source line ended in "\r" (a CRLF file). Endings are marked only in a file whose changed lines mix
  // CRLF and LF, so a change of endings alone does not look like identical removed and added lines.
  let carriage = new Set<DiffRow>();
  const finish = () => {
    if (!current) return;
    current.text = source.join("\n").replace(/\n+$/, "");
    const changed = current.rows.filter((row) => row.type === "add" || row.type === "del");
    const mixed = changed.some((row) => carriage.has(row)) && changed.some((row) => !carriage.has(row));
    if (mixed) {
      for (const row of changed) {
        if (carriage.has(row)) row.pieces = [{ text: row.pieces.map((piece) => piece.text).join("") + "␍" }];
      }
    }
    current.rows = withWordChanges(current.rows);
    files.push(current);
    carriage = new Set();
  };
  const lines = text.split("\n");
  if (lines.at(-1) === "") lines.pop();
  for (const raw of lines) {
    // git ends lines with "\n" only: a trailing "\r" is the file's CRLF, any other "\r" is content shown as ␍.
    const ended = raw.endsWith("\r");
    const line = (ended ? raw.slice(0, -1) : raw).replaceAll("\r", "␍");
    const header = /^diff --git a\/(.+?) b\/(.+)$/.exec(line);
    if (header) {
      finish();
      current = { path: header[2]!, rows: [], add: 0, del: 0, text: "" };
      source = [raw];
      inHunk = false;
      continue;
    }
    if (!current) continue;
    source.push(raw);
    const hunk = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/.exec(line);
    if (hunk) {
      inHunk = true;
      oldLine = Number(hunk[1]);
      newLine = Number(hunk[2]);
      current.rows.push({ old: null, cur: null, type: "meta", pieces: piecesFor(line) });
      continue;
    }
    if (!inHunk) {
      const target = /^\+\+\+ b\/(.+)$/.exec(line);
      if (target) current.path = target[1]!;
      else if (/^(Binary files|new file mode|deleted file mode|rename from|rename to)/.test(line)) {
        current.rows.push({ old: null, cur: null, type: "meta", pieces: piecesFor(line) });
      }
      continue;
    }
    if (line.startsWith("+")) {
      const row: DiffRow = { old: null, cur: newLine++, type: "add", pieces: piecesFor(line.slice(1)) };
      if (ended) carriage.add(row);
      current.rows.push(row);
      current.add += 1;
    } else if (line.startsWith("-")) {
      const row: DiffRow = { old: oldLine++, cur: null, type: "del", pieces: piecesFor(line.slice(1)) };
      if (ended) carriage.add(row);
      current.rows.push(row);
      current.del += 1;
    } else if (line.startsWith("\\")) {
      current.rows.push({ old: null, cur: null, type: "meta", pieces: piecesFor(line) });
    } else {
      current.rows.push({ old: oldLine++, cur: newLine++, type: "ctx", pieces: piecesFor(line.startsWith(" ") ? line.slice(1) : line) });
    }
  }
  finish();
  return files;
}
