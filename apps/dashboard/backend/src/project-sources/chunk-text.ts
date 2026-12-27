const TARGET_CHUNK_CHARS = 1200;
const CHUNK_OVERLAP_CHARS = 150;
const MIN_NATURAL_BREAK_OFFSET = 600;
const SENTENCE_ENDINGS = new Set(['.', '!', '?', '。', '！', '？']);

function splitParagraphs(text: string): string[] {
  const paragraphs = text.split(/\n(?:[ \t]*\n)+/)
    .map((paragraph) => paragraph.trim())
    .filter((paragraph) => paragraph.length > 0);
  return attachStandaloneHeadings(paragraphs);
}

function attachStandaloneHeadings(paragraphs: string[]): string[] {
  const blocks: string[] = [];
  for (let index = 0; index < paragraphs.length; index += 1) {
    let block = paragraphs[index];
    if (isStandaloneHeading(block)) {
      while (index + 1 < paragraphs.length && isStandaloneHeading(paragraphs[index + 1])) {
        block += `\n${paragraphs[index + 1]}`;
        index += 1;
      }
      if (index + 1 < paragraphs.length) {
        block += `\n${paragraphs[index + 1]}`;
        index += 1;
      }
    }
    blocks.push(block);
  }
  return blocks;
}

function isStandaloneHeading(text: string): boolean {
  return /^#{1,6}[ \t]+\S[^\n]*$/.test(text);
}

function findNaturalBreak(chars: string[], start: number, hardEnd: number): number | null {
  const earliest = Math.min(start + MIN_NATURAL_BREAK_OFFSET, hardEnd);
  for (let index = hardEnd - 1; index >= earliest; index -= 1) {
    if (chars[index] === '\n' && !endsMarkdownHeading(chars, index)) return index + 1;
    if (SENTENCE_ENDINGS.has(chars[index]) && isSentenceBoundary(chars, index, hardEnd)) {
      return index + 1;
    }
  }
  return null;
}

function endsMarkdownHeading(chars: string[], newlineIndex: number): boolean {
  let lineStart = newlineIndex - 1;
  while (lineStart >= 0 && chars[lineStart] !== '\n') lineStart -= 1;
  const line = chars.slice(lineStart + 1, newlineIndex).join('').trim();
  return /^#{1,6}[ \t]+\S/u.test(line);
}

function isSentenceBoundary(chars: string[], index: number, hardEnd: number): boolean {
  let next = index + 1;
  while (next < hardEnd && ['"', "'", '”', '’', ')', ']', '»'].includes(chars[next])) next += 1;
  return next === hardEnd || /\s/u.test(chars[next]);
}

function makeChunks(text: string): string[] {
  const chars = Array.from(text);
  if (chars.length <= TARGET_CHUNK_CHARS) return [text];

  const chunks: string[] = [];
  let start = 0;
  while (start < chars.length) {
    const hardEnd = Math.min(start + TARGET_CHUNK_CHARS, chars.length);
    const end = hardEnd === chars.length
      ? hardEnd
      : findNaturalBreak(chars, start, hardEnd) ?? hardEnd;
    chunks.push(chars.slice(start, end).join(''));
    if (end === chars.length) break;
    start = end - CHUNK_OVERLAP_CHARS;
  }
  return chunks;
}

export function chunkText(text: string): string[] {
  const paragraphs = splitParagraphs(text);
  if (paragraphs.length === 0) return [];
  return makeChunks(paragraphs.join('\n\n'));
}
