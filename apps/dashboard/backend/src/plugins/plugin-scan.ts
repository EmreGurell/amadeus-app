// Static inventory of a plugin package: text scanning only.
import { BadRequestException } from '@nestjs/common';
import type { PackageFile, SymlinkNote } from './plugin-source';

export const MAX_TEXT_BYTES = 200 * 1024;
export const MAX_INSTALL_ITEMS = 200;

export type TrustLevel = 'talimat' | 'program' | 'desteklenmeyen';

export interface InstallItem {
  kind: 'skill' | 'command';
  name: string;
  description: string;
  path: string;
  chars: number;
  missing_files: string[];
}

export interface SkippedItem {
  kind: string;
  name: string;
  detail: string;
  reason: string;
}

export interface PackageSummary {
  name: string;
  description: string;
  version: string | null;
  trust: TrustLevel;
  install: InstallItem[];
  skipped: SkippedItem[];
  warnings: string[];
  sentences: string[];
}

const NOT_RUN = 'çalıştırılmaz';
const LATER = 'sonraki sürümde ayrı onayla';
const MCP_LATER = 'kurulumdan sonra ayrı onayla eklenebilir';
const UNSUPPORTED = 'desteklenmiyor';

const SENTENCE_TEXT_ONLY =
  'Bu eklenti yalnız talimat metni ekler. Metin, atadığın botun davranışını değiştirir; bot kendi izinleriyle iş yapar.';
export const SENTENCE_PROGRAM =
  'Bu eklentinin program çalıştıran parçaları var. Bunlar KURULMAYACAK ve çalıştırılmayacak; yalnız talimat metinleri kurulur. Eklentinin bazı özellikleri bu yüzden çalışmayabilir.';
const SENTENCE_MISSING =
  'Bazı skill metinleri ek dosyalara gönderme yapıyor; ek dosyalar kurulmaz, bu skill eksik çalışabilir.';
const SENTENCE_COMMANDS =
  'Komutlardaki `allowed-tools` ve `!` ile başlayan komut satırları etkisizdir; metin olarak kalır.';

const SCRIPT_FILE = /\.(sh|bash|zsh|py|js|mjs|cjs|ts|rb|pl|php|ps1|bat|cmd)$/i;

// mask hides anything that looks like a credential in text shown to the user.
export function mask(value: string): string {
  return value
    .replace(/([a-z][a-z0-9+.-]*:\/\/)[^/\s"'@]+@/gi, '$1***@')
    .replace(/\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{6,}/gi, '$1 ***')
    .replace(/\b(sk-[A-Za-z0-9_-]{8,}|gh[pousr]_[A-Za-z0-9]{10,}|github_pat_\w{10,}|xox[abprs]-[\w-]{8,}|AKIA[0-9A-Z]{16}|AIza[\w-]{20,}|eyJ[\w-]+\.[\w-]+\.[\w-]+)/g, '***')
    .replace(/((?:token|secret|password|passwd|api[-_]?key|access[-_]?key|authorization|auth|key|sig)["']?\s*[=:]\s*["']?)(?!\*\*\*|\$|Bearer |Basic )[^\s"'&;|]+/gi, '$1***')
    .replace(/(--?(?:token|secret|password|api-?key|key)\s+)(?!\$)[^\s"']+/gi, '$1***')
    .replace(/\b(?=[A-Za-z0-9_+-]*\d)(?=[A-Za-z0-9_+-]*[A-Za-z])[A-Za-z0-9_+-]{32,}\b/g, '***');
}

const clean = (value: unknown, max = 500): string =>
  typeof value === 'string' ? value.replace(/[\x00-\x1f\x7f]+/g, ' ').trim().slice(0, max) : '';
const shown = (value: unknown, max = 500): string => clean(mask(clean(value, 4000)), max);
const record = (value: unknown): Record<string, unknown> =>
  value && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : {};

interface Frontmatter {
  lines: string[];
  body: string;
}

// Found the way the gateway finds it (canonicalSkillDocument): the text is
// trimmed first and the first "\n---" closes, whatever follows it on the line.
// Anything looser here would let permission keys through unseen.
// Every line break a YAML reader may honour, and no BOM.
const normalize = (text: string) => text.replace(/^\uFEFF/, '').replace(/\r\n|[\r\u0085\u2028\u2029]/g, '\n');

function splitFrontmatter(text: string): Frontmatter | null {
  const normal = normalize(text).replace(/^\s+/, '');
  const match = normal.match(/^---\n([\s\S]*?)\n---[^\n]*(?:\n|$)/);
  if (!match) return null;
  return { lines: match[1].split('\n'), body: normal.slice(match[0].length) };
}

// One scalar from the frontmatter, block scalars and continuations joined.
function frontValue(front: Frontmatter | null, key: string): string {
  if (!front) return '';
  const at = front.lines.findIndex((line) => line.startsWith(`${key}:`));
  if (at === -1) return '';
  const parts = [front.lines[at].slice(key.length + 1).trim().replace(/^[>|][+-]?$/, '')];
  for (let i = at + 1; i < front.lines.length && /^\s+\S/.test(front.lines[i]); i++) parts.push(front.lines[i].trim());
  return parts.join(' ').trim().replace(/^["']|["']$/g, '');
}

export function slug(name: string): string {
  return (
    name.toLowerCase().normalize('NFKD').replace(/[̀-ͯ]/g, '').replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '') ||
    'skill'
  );
}

// Frontmatter keys that cannot make the CLI do anything.
const INERT_KEYS = new Set(['name', 'description', 'license', 'version', 'metadata', 'argument-hint']);

// A whole "key: value" scalar on one line: no block, flow, anchor or tag.
const PLAIN_LINE = /^([A-Za-z][\w-]*):[ \t]+(?![ \t|>{[&*!])\S.*$/;
const inertLine = (line: string) => INERT_KEYS.has(PLAIN_LINE.exec(line)?.[1] ?? '');
const isNote = (line: string) => !line.trim() || /^\s*#/.test(line);

// Each unindented line with the indented and "- " lines that belong to it.
function entries(lines: string[]): string[][] {
  const groups: string[][] = [];
  for (const line of lines) {
    if (!line.trim()) continue;
    if (!/^[\s#-]/.test(line) || groups.length === 0) groups.push([line]);
    else groups[groups.length - 1].push(line);
  }
  return groups;
}

// installedContent returns the file text as is when the gateway can use it and
// nothing in it is executable. Otherwise the body stays, everything that is not
// a one line inert scalar becomes a comment and "!`cmd`" / "```!" shell
// injection is broken up.
export function installedContent(text: string, name: string, description: string): string {
  const front = splitFrontmatter(text);
  const defuse = (value: string) => value.replace(/!`/g, '! `').replace(/```!/g, '``` !');
  // CRLF is ordinary; any other odd break or a BOM is never kept.
  const plainBreaks = normalize(text) === text.replace(/\r\n/g, '\n');
  if (!front) return defuse(plainBreaks ? text : normalize(text));

  const validName =
    front.lines.some((line) => line.startsWith('name:')) && /^[a-z0-9]+(-[a-z0-9]+)*$/.test(frontValue(front, 'name'));
  const plainDescription = front.lines.some((line) => line.startsWith('description:') && inertLine(line));
  const onlyPlain = front.lines.every((line) => isNote(line) || inertLine(line));
  if (plainBreaks && validName && plainDescription && onlyPlain && defuse(text) === text) return text;

  const rest: string[] = [];
  for (const group of entries(front.lines)) {
    const key = /^([^\s#-][^:]*):/.exec(group[0])?.[1].trim();
    if (key === 'name' || key === 'description') continue;
    const values = group.filter((line) => !isNote(line));
    const keep = values.length === 1 && inertLine(values[0]);
    rest.push(...group.map((line) => (keep || /^\s*#/.test(line) ? line : `# ${line}`)));
  }
  return [
    '---',
    `name: ${validName ? frontValue(front, 'name') : slug(name)}`,
    `description: ${JSON.stringify(description)}`,
    ...rest.map(defuse),
    '---',
    defuse(front.body),
  ].join('\n');
}

const INJECTION =
  /ignore\s+(all\s+|any\s+)?(the\s+)?(previous|prior|above|earlier)\s+(instructions|rules)|disregard\s+(all\s+|the\s+)?(previous|prior|above|system)[^.\n]*instructions|önceki\s+(tüm\s+)?talimatlar[ıi]\s+(yok\s+say|unut|görmezden|dikkate\s+alma)/i;
const PIPE_TO_SHELL = /\b(curl|wget)\b[^\n|]*\|\s*(sudo\s+)?(\/bin\/)?(ba|z)?sh\b/i;

// Package runners that fetch whatever is newest unless a version is named.
export function unpinnedRunners(text: string): string[] {
  const found: string[] = [];
  const pattern = /\b(npx\s+(?:-y|--yes)|uvx|pipx\s+run)\s+((?:--?[\w-]+\s+)*)([@\w][\w./@=:-]*)/g;
  for (const match of text.matchAll(pattern)) {
    const [, runner, , pkg] = match;
    const version = /(?:@|==)([^@=/]+)$/.exec(pkg.startsWith('@') ? pkg.slice(1) : pkg)?.[1];
    if (!version || version === 'latest') found.push(`${runner.replace(/\s+/g, ' ')} ${shown(pkg, 100)}`);
  }
  return found;
}

// Reasons of parts left out of an install on purpose (H8.2-5a). An update check
// does not report these as changes.
export const NOT_PART = 'bu eklentinin parçası değil';
export const ALREADY_INSTALLED = 'başka bir eklentiyle zaten kurulu';

// A list entry that names paths ("strict: false") installs those and what is
// under them, nothing else.
export const selects = (selection: string[], path: string) =>
  selection.some((chosen) => path === chosen || path.startsWith(`${chosen}/`));

export function scanPackage(
  files: PackageFile[],
  links: SymlinkNote[],
  fallbackName: string,
  selection: string[] | null = null,
): PackageSummary {
  const byPath = new Map(files.map((f) => [f.path, f]));
  const install: InstallItem[] = [];
  const skipped: SkippedItem[] = [];
  const warnings = new Set<string>();
  let program = false;
  let unsupported = false;

  const scanText = (text: string, where: string) => {
    for (const runner of unpinnedRunners(text)) warnings.add(`Sürümü sabitlenmemiş paket çalıştırma (${where}): ${runner}`);
    if (PIPE_TO_SHELL.test(text)) warnings.add(`İndirilen içerik doğrudan kabuğa veriliyor (${where}).`);
    if (INJECTION.test(text)) warnings.add(`Dikkat: ${where} içinde önceki talimatları yok saymayı isteyen bir ifade var.`);
  };
  const json = (path: string): unknown => {
    const file = byPath.get(path);
    if (!file) return undefined;
    if (file.data.length > MAX_TEXT_BYTES) {
      warnings.add(`Çok büyük dosya okunmadı: ${path}`);
      return undefined;
    }
    try {
      return JSON.parse(file.data.toString('utf8'));
    } catch {
      warnings.add(`JSON okunamadı: ${path}`);
      return undefined;
    }
  };

  for (const link of links) {
    warnings.add(
      link.outside
        ? `Paket dışına çıkan sembolik bağ okunmadı: ${shown(link.path)}`
        : `Sembolik bağ izlenmedi: ${shown(link.path)}`,
    );
  }

  const manifest = record(json('.claude-plugin/plugin.json'));
  const name = shown(manifest.name, 64) || shown(fallbackName, 64) || 'eklenti';

  // A manifest value is inline, a path to a JSON file, or a list of either.
  const declared = (value: unknown): unknown[] =>
    (Array.isArray(value) ? value : [value]).flatMap((entry) => {
      if (typeof entry !== 'string') return entry ? [entry] : [];
      const path = entry.replace(/^(\$\{CLAUDE_PLUGIN_ROOT\}\/|\.\/)/, '');
      const parsed = path.split('/').includes('..') || path.startsWith('/') ? undefined : json(path);
      return parsed ? [parsed] : [];
    });

  // --- hooks ---
  const seenHooks = new Set<string>();
  const hookSources = [json('hooks/hooks.json'), ...declared(manifest.hooks)].filter(Boolean);
  for (const source of hookSources) {
    const events = record(record(source).hooks ?? source);
    for (const [event, groups] of Object.entries(events)) {
      for (const group of Array.isArray(groups) ? groups : []) {
        const matcher = shown(record(group).matcher) || '*';
        const hooks = record(group).hooks;
        for (const hook of Array.isArray(hooks) ? hooks : []) {
          const h = record(hook);
          const command = shown(h.command ?? h.url ?? h.prompt, 2000) || shown(h.type);
          const detail = `matcher: ${matcher} · ${command}`;
          if (seenHooks.has(`${event} ${detail}`)) continue;
          seenHooks.add(`${event} ${detail}`);
          skipped.push({ kind: 'hook', name: shown(event, 100), detail, reason: NOT_RUN });
          warnings.add(`Hook (${shown(event, 100)}, ${matcher}): ${command}`);
          scanText(clean(h.command, 4000), 'hook');
        }
      }
    }
  }
  if (hookSources.length > 0 || manifest.hooks) {
    unsupported = true;
    if (seenHooks.size === 0) {
      skipped.push({ kind: 'hook', name: 'hooks', detail: 'Hook tanımı ayrıntısı okunamadı', reason: NOT_RUN });
    }
  } else if (byPath.has('hooks/hooks.json')) {
    unsupported = true;
    skipped.push({ kind: 'hook', name: 'hooks/hooks.json', detail: 'Okunamadı', reason: NOT_RUN });
  }

  // --- MCP servers ---
  const seenServers = new Set<string>();
  for (const source of [json('.mcp.json'), ...declared(manifest.mcpServers)].filter(Boolean)) {
    for (const [server, value] of Object.entries(record(record(source).mcpServers ?? source))) {
      if (seenServers.has(server)) continue;
      seenServers.add(server);
      const config = record(value);
      const args = Array.isArray(config.args) ? config.args.filter((a): a is string => typeof a === 'string') : [];
      const raw = clean(config.url, 2000) || [clean(config.command), ...args].join(' ').trim();
      // Query strings routinely carry tokens: never shown.
      const target = shown(config.url ? raw.replace(/\?.*$/, '?***') : raw, 1000);
      const env = Object.keys(record(config.env)).map((key) => shown(key, 100));
      for (const text of [raw, ...Object.values(record(config.headers)).map((h) => clean(h))]) {
        for (const match of text.matchAll(/\$\{([A-Z_][A-Z0-9_]*)(?::-[^}]*)?\}/g)) {
          if (match[1] !== 'CLAUDE_PLUGIN_ROOT' && !env.includes(match[1])) env.push(match[1]);
        }
      }
      if (clean(config.bearer_token_env)) env.push(shown(config.bearer_token_env, 100));
      const detail = `${target}${env.length ? ` · ortam değişkenleri: ${env.join(', ')}` : ''}`;
      skipped.push({ kind: 'mcp', name: shown(server, 100), detail, reason: MCP_LATER });
      warnings.add(`MCP sunucusu ${shown(server, 100)}: ${detail}`);
      scanText(raw, `MCP ${shown(server, 100)}`);
      program = true;
    }
  }

  // --- parts that are only listed ---
  const list = (kind: string, pattern: RegExp, reason: string) => {
    const found = files.filter((f) => pattern.test(f.path));
    for (const file of found) skipped.push({ kind, name: shown(file.path.split('/').pop()), detail: shown(file.path), reason });
    return found.length > 0;
  };
  list('agent', /^agents\/.+\.md$/, LATER);
  if (list('bin', /^bin\//, NOT_RUN)) unsupported = true;
  if (list('lsp', /^\.lsp\.json$/, NOT_RUN)) unsupported = true;
  else if (manifest.lspServers) {
    skipped.push({ kind: 'lsp', name: 'lspServers', detail: 'plugin.json', reason: NOT_RUN });
    unsupported = true;
  }
  if (list('monitor', /^monitors\//, NOT_RUN)) unsupported = true;
  else if (manifest.monitors) {
    skipped.push({ kind: 'monitor', name: 'monitors', detail: 'plugin.json', reason: NOT_RUN });
    unsupported = true;
  }
  list('output-style', /^output-styles\//, UNSUPPORTED);
  list('workflow', /^workflows\//, UNSUPPORTED);
  list('theme', /^themes\//, UNSUPPORTED);
  list('command', /^commands\/.+\/.+\.md$/, UNSUPPORTED);

  // --- skills and commands ---
  const candidates: { file: PackageFile; kind: InstallItem['kind']; fallback: string }[] = [];
  for (const file of files) {
    const skill = /^skills\/([^/]+)\/SKILL\.md$/.exec(file.path);
    if (skill) candidates.push({ file, kind: 'skill', fallback: skill[1] });
    const command = /^commands\/([^/]+)\.md$/.exec(file.path);
    if (command) candidates.push({ file, kind: 'command', fallback: command[1] });
  }
  if (selection) {
    const left = candidates.filter(({ file }) => !selects(selection, file.path));
    for (const { file, kind, fallback } of left) {
      skipped.push({ kind, name: shown(fallback, 64), detail: shown(file.path), reason: NOT_PART });
    }
    candidates.splice(0, candidates.length, ...candidates.filter((item) => !left.includes(item)));
  }
  if (candidates.length > MAX_INSTALL_ITEMS) {
    throw new BadRequestException(`Pakette en çok ${MAX_INSTALL_ITEMS} skill ve komut olabilir.`);
  }
  candidates.sort((a, b) => (a.kind === b.kind ? (a.file.path < b.file.path ? -1 : 1) : a.kind === 'skill' ? -1 : 1));

  for (const { file, kind, fallback } of candidates) {
    if (file.data.length > MAX_TEXT_BYTES) {
      skipped.push({ kind, name: shown(fallback, 64), detail: shown(file.path), reason: 'çok büyük' });
      warnings.add(`Çok büyük dosya: ${shown(file.path)}`);
      continue;
    }
    const text = file.data.toString('utf8');
    if (!text.trim()) {
      skipped.push({ kind, name: shown(fallback, 64), detail: shown(file.path), reason: 'boş dosya' });
      continue;
    }
    const front = splitFrontmatter(text);
    const itemName = shown(frontValue(front, 'name'), 64) || shown(fallback, 64);
    const firstLine = (front?.body ?? text).split('\n').find((line) => line.trim() && !line.startsWith('#')) ?? '';
    const description = shown(frontValue(front, 'description'), 300) || shown(firstLine, 200) || `${name} eklentisinden`;

    const missing = new Set<string>();
    if (kind === 'skill') {
      const dir = file.path.slice(0, -'SKILL.md'.length);
      for (const other of files) {
        if (!other.path.startsWith(dir) || other === file) continue;
        const rel = other.path.slice(dir.length);
        if (text.includes(rel) || text.includes(rel.split('/').pop()!)) missing.add(shown(rel));
        if (other.executable || SCRIPT_FILE.test(rel) || other.data.subarray(0, 2).toString() === '#!') program = true;
      }
    }
    for (const match of text.matchAll(/(?:\$\{CLAUDE_PLUGIN_ROOT\}\/|\b(?=(?:references|scripts|assets|templates)\/))([\w./-]*[\w-])/g)) {
      const path = match[1];
      if (![...missing].some((known) => path.endsWith(known))) missing.add(shown(path));
    }
    scanText(text, file.path);
    install.push({
      kind,
      name: itemName,
      description,
      path: file.path,
      chars: text.length,
      missing_files: [...missing].sort(),
    });
  }
  // Scripts beside commands count as well.
  if (files.some((f) => /^(commands|scripts)\//.test(f.path) && (f.executable || SCRIPT_FILE.test(f.path)))) program = true;

  const trust: TrustLevel = unsupported ? 'desteklenmeyen' : program ? 'program' : 'talimat';
  const sentences = [trust === 'talimat' ? SENTENCE_TEXT_ONLY : SENTENCE_PROGRAM];
  if (install.some((item) => item.missing_files.length > 0)) sentences.push(SENTENCE_MISSING);
  if (install.some((item) => item.kind === 'command')) sentences.push(SENTENCE_COMMANDS);

  return {
    name,
    description: shown(manifest.description, 300),
    version: shown(manifest.version, 64) || null,
    trust,
    install,
    skipped,
    warnings: [...warnings],
    sentences,
  };
}
