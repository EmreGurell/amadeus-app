// An answer comes from the gateway in whole blocks (router.StreamEvent); like the desktop's word reveal, the phone
// writes a block out word by word, so it is read as it comes.

export const REVEAL_TICK_MS = 50;
// However long a block is, it is out after about this many ticks.
const REVEAL_TICKS = 70;

/** Where the next word ends after `from`. */
function wordEnd(text: string, from: number): number {
  let at = from;
  while (at < text.length && /\s/.test(text[at]!)) at += 1;
  while (at < text.length && !/\s/.test(text[at]!)) at += 1;
  return at;
}

/** How many characters a tick adds while `left` are still to come. */
export const revealStep = (left: number): number => Math.max(1, Math.ceil(left / REVEAL_TICKS));

/** The end of what is shown after one more tick: whole words, at least `step` characters. */
export function nextReveal(text: string, shown: number, step: number): number {
  let at = shown;
  do at = wordEnd(text, at); while (at < text.length && at - shown < step);
  return at;
}

const count = (text: string, mark: RegExp) => (text.match(mark) ?? []).length;

/** The first `shown` characters as Markdown that reads well: a mark still waiting for its other half is closed or left out. */
export function revealedText(text: string, shown: number): string {
  if (shown >= text.length) return text;
  const part = text.slice(0, shown);
  // An open code fence is code up to the end already.
  if (count(part, /^\s*```/gm) % 2 === 1) return part;
  const start = part.lastIndexOf('\n') + 1;
  let line = part.slice(start);
  if (count(line, /`/g) % 2 === 1) return `${part}\``;
  const plain = line.replace(/`[^`]*`/g, (code) => ' '.repeat(code.length));
  // "[name](addre": nothing of the link until it is whole.
  const link = /!?\[[^\]]*(?:\](?:\([^)]*)?)?$/.exec(plain);
  if (link && !/^!?\[[ xX]?\]?$/.test(link[0])) line = line.slice(0, link.index);
  const bold = count(line.replace(/`[^`]*`/g, ''), /\*\*/g) % 2 === 1;
  if (bold) line = /\*\*\s*$/.test(line) ? line.replace(/\*\*\s*$/, '') : `${line.trimEnd()}**`;
  return part.slice(0, start) + line;
}
