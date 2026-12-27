// H8.2-3: pure helpers for comparing an installed plugin with a fresh copy of
// its source. Nothing here touches the database or the disk.
import { mask } from './plugin-scan';
import type { ConnectionDescription } from './plugin-mcp';

export const MAX_DIFF_LINES = 80;
export const MAX_DIFF_INPUT_LINES = 2000;
const CONTEXT_LINES = 2;
const MAX_LINE_CHARS = 300;

export interface ShownLine {
  text: string;
  // Set when the line was cut at MAX_LINE_CHARS; chars is its full length.
  cut?: true;
  chars?: number;
}

export interface DiffLine extends ShownLine {
  op: '+' | '-' | ' ';
}

export interface LineDiff {
  diff: DiffLine[];
  truncated: boolean;
  more_lines: number;
  // Set instead of a diff when a file is too long to compare.
  note?: string;
  // True when anything of this item stayed unseen: lines left out, a file not
  // compared, or a line cut.
  not_fully_shown: boolean;
}

export interface BodyView {
  body_lines: ShownLine[];
  body_truncated: boolean;
  more_lines: number;
  not_fully_shown: boolean;
}

const lines = (text: string) => {
  const parts = text.replace(/\r\n?/g, '\n').split('\n');
  if (parts.at(-1) === '') parts.pop();
  return parts;
};

// Shown text: credentials masked, control characters gone, long lines cut
// (and marked as cut, with their full length).
function shownLine(line: string): ShownLine {
  const full = mask(line).replace(/[\x00-\x1f\x7f]+/g, ' ');
  return full.length > MAX_LINE_CHARS
    ? { text: full.slice(0, MAX_LINE_CHARS), cut: true, chars: full.length }
    : { text: full };
}

// The text a new skill or command would be installed with, as shown.
export function bodyView(text: string): BodyView {
  const all = lines(text);
  const shown = all.slice(0, MAX_DIFF_LINES).map(shownLine);
  const more = Math.max(0, all.length - MAX_DIFF_LINES);
  return {
    body_lines: shown,
    body_truncated: more > 0,
    more_lines: more,
    not_fully_shown: more > 0 || shown.some((line) => line.cut),
  };
}

// A line diff by longest common subsequence, with a few lines of context
// around each change. Bounded: 2000 lines a side.
export function lineDiff(before: string, after: string): LineDiff {
  const a = lines(before);
  const b = lines(after);
  if (a.length > MAX_DIFF_INPUT_LINES || b.length > MAX_DIFF_INPUT_LINES) {
    return {
      diff: [],
      truncated: false,
      more_lines: 0,
      note: `Fark gösterilemiyor, ${a.length} → ${b.length} satır`,
      not_fully_shown: true,
    };
  }
  let head = 0;
  while (head < a.length && head < b.length && a[head] === b[head]) head++;
  let tail = 0;
  while (tail < a.length - head && tail < b.length - head && a[a.length - 1 - tail] === b[b.length - 1 - tail]) tail++;
  const x = a.slice(head, a.length - tail);
  const y = b.slice(head, b.length - tail);

  const width = y.length + 1;
  const table = new Uint16Array((x.length + 1) * width);
  for (let i = x.length - 1; i >= 0; i--) {
    for (let j = y.length - 1; j >= 0; j--) {
      table[i * width + j] =
        x[i] === y[j] ? table[(i + 1) * width + j + 1] + 1 : Math.max(table[(i + 1) * width + j], table[i * width + j + 1]);
    }
  }
  const ops: DiffLine[] = a.slice(0, head).map((text) => ({ op: ' ', text }));
  let i = 0;
  let j = 0;
  while (i < x.length || j < y.length) {
    if (i < x.length && j < y.length && x[i] === y[j]) {
      ops.push({ op: ' ', text: x[i] });
      i++;
      j++;
    } else if (j < y.length && (i === x.length || table[i * width + j + 1] >= table[(i + 1) * width + j])) {
      ops.push({ op: '+', text: y[j++] });
    } else {
      ops.push({ op: '-', text: x[i++] });
    }
  }
  for (const text of a.slice(a.length - tail)) ops.push({ op: ' ', text });

  const keep = ops.map((op) => op.op !== ' ');
  const near = keep.map((_, at) => {
    for (let d = -CONTEXT_LINES; d <= CONTEXT_LINES; d++) if (keep[at + d]) return true;
    return false;
  });
  const shown = ops.filter((_, at) => near[at]).map((op) => ({ op: op.op, ...shownLine(op.text) }));
  const more = Math.max(0, shown.length - MAX_DIFF_LINES);
  const diff = shown.slice(0, MAX_DIFF_LINES);
  return { diff, truncated: more > 0, more_lines: more, not_fully_shown: more > 0 || diff.some((line) => line.cut) };
}

// What the user sees of a server definition. Two definitions that look the
// same to the user are the same: this is what "changed" is decided on.
export function connectionSignature(description: ConnectionDescription): string {
  return JSON.stringify([
    description.transport,
    description.supported,
    description.reason ?? null,
    description.command_line ?? null,
    description.url ?? null,
    description.fields.map((f) => [f.name, f.secret, f.default ?? null]).sort((p, q) => (String(p[0]) < String(q[0]) ? -1 : 1)),
  ]);
}

export interface ConnectionShape {
  transport: ConnectionDescription['transport'];
  supported: boolean;
  reason?: string;
  command_line?: string;
  url?: string;
  env_names: string[];
}

export function connectionShape(description: ConnectionDescription): ConnectionShape {
  return {
    transport: description.transport,
    supported: description.supported,
    ...(description.reason ? { reason: description.reason } : {}),
    ...(description.command_line ? { command_line: description.command_line } : {}),
    ...(description.url ? { url: description.url } : {}),
    env_names: description.fields.map((f) => f.name),
  };
}

const HARMLESS_OPTIONS = new Set(['-y', '--yes', '-q', '--quiet']);

// Where a connection goes, ignoring the parts that may move between versions.
// A secret may follow a connection only while this stays the same.
export function connectionTarget(connection: unknown): string | null {
  const c = (connection && typeof connection === 'object' ? connection : {}) as Record<string, unknown>;
  if (c.transport === 'http' && typeof c.url === 'string') {
    try {
      const url = new URL(c.url);
      const port = url.port || (url.protocol === 'https:' ? '443' : url.protocol === 'http:' ? '80' : '');
      return `http|${url.protocol}|${url.hostname.toLowerCase()}|${port}`;
    } catch {
      return null;
    }
  }
  if (c.transport === 'stdio' && typeof c.command === 'string') {
    const runner = c.command.split(/[\\/]/).pop()!.toLowerCase();
    const args = Array.isArray(c.args) ? c.args.filter((a): a is string => typeof a === 'string') : [];
    const dlx = ['pnpm', 'yarn'].includes(runner) && args[0] === 'dlx';
    const run = runner === 'pipx' && args[0] === 'run';
    const lead = ['npx', 'bunx', 'uvx'].includes(runner) || dlx || run;
    // Anything that is not a package runner line is compared as a whole.
    if (!lead) return `stdio|${runner}|${JSON.stringify(args)}`;
    const rest = dlx || run ? args.slice(1) : args;
    // Only these options are known to leave the target alone. Any other
    // option before the package (one with a value, one with "=", one never
    // seen) may change what is fetched, so the target is unknown.
    let pkg: string | undefined;
    for (const part of rest) {
      if (!part.startsWith('-')) {
        pkg = part;
        break;
      }
      if (!HARMLESS_OPTIONS.has(part)) return null;
    }
    if (pkg === undefined) return null;
    // Without the version: "@scope/name@1.2.3" and "name==1.2.3" are "@scope/name" and "name".
    const name = pkg.replace(/^(@?[^@=]+)(?:@|==).*$/, '$1');
    return `stdio|${runner}${args[0] === 'dlx' || args[0] === 'run' ? ` ${args[0]}` : ''}|${name}`;
  }
  return null;
}

// Equal, known targets only: an unreadable one never keeps a secret.
export function sameTarget(before: unknown, after: unknown): boolean {
  const a = connectionTarget(before);
  return a !== null && a === connectionTarget(after);
}
