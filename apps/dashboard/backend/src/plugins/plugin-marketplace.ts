// H8.2-5a: reading a plugin list (.claude-plugin/marketplace.json). The file is
// untrusted text: it is parsed, cleaned and cut down to a snapshot. Nothing in
// it is run, fetched or installed here.
import { BadRequestException } from '@nestjs/common';
import { join } from 'node:path';
import { mask } from './plugin-scan';
import { parsePluginSource, type PluginSource } from './plugin-source';

export const MAX_LIST_BYTES = 1024 * 1024;
export const MAX_LIST_ENTRIES = 500;
const MAX_NAME = 80;
const MAX_DESCRIPTION = 300;
const MAX_PATHS = 200;
const MAX_CATEGORY = 40;

export interface ListedExtra {
  kind: 'hook' | 'mcp' | 'agent' | 'lsp';
  detail: string;
  reason: string;
}

export interface ListedPlugin {
  name: string;
  description: string;
  version: string | null;
  // What the list files it under ("security", "design"); a snapshot read before this field has none.
  category?: string;
  supported: boolean;
  reason?: string;
  // An address parsePluginSource accepts; only for a supported entry.
  source?: string;
  strict: boolean;
  // Paths a "strict: false" entry names (null = what the package has).
  selection: string[] | null;
  extras: ListedExtra[];
}

export interface ParsedMarketplace {
  name: string;
  items: ListedPlugin[];
  omitted: number;
  invalid: number;
}

const refuse = (message: string): never => {
  throw new BadRequestException(message);
};

const HIDDEN = /[\p{Cf}\p{Zl}\p{Zp}\p{Co}\u0080-\u009f]/u;

// Text shown to the person: no control, invisible or bidi characters, no
// secret-looking values, cut to length.
export function cleanText(value: unknown, max: number): string {
  if (typeof value !== 'string') return '';
  const text = value.slice(0, 4000).replace(/[\x00-\x1f\x7f\u2028\u2029]+/g, ' ').replace(/[\p{Cf}\p{Co}\u0080-\u009f]/gu, '');
  return mask(text).replace(/\s+/g, ' ').trim().slice(0, max);
}

const record = (value: unknown): Record<string, unknown> | null =>
  value && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : null;

// A folder path inside a package: "./a/b", "a/b" and "a/b/" all give "a/b".
// Never absolute, never "..", never anything a path parser could read twice.
function relPath(value: unknown, mustStartWithDot: boolean): string | null {
  if (typeof value !== 'string' || value.length > 300 || /[\x00-\x1f\x7f\\]/.test(value) || HIDDEN.test(value)) return null;
  if (value.startsWith('/')) return null;
  if (mustStartWithDot && value !== '.' && !value.startsWith('./')) return null;
  const parts = value.split('/').filter((part) => part && part !== '.');
  return parts.includes('..') ? null : parts.join('/');
}

const REPO = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;
const SHA = /^([0-9a-f]{40}|[0-9a-f]{64})$/i;
const REF = /^[A-Za-z0-9._/+-]+$/;

function githubUrl(repo: unknown): string | null {
  if (typeof repo !== 'string') return null;
  const name = repo.replace(/\.git$/, '');
  if (!REPO.test(name) || name.split('/').some((part) => part === '.' || part === '..')) return null;
  return `https://github.com/${name}.git`;
}

type Built = { source: string } | { reason: string };

// One address from its parts, then through the shared parser; what comes out
// must be exactly the parts that went in (a colon or hash cannot smuggle a
// folder or ref, a link cannot carry a user name).
function address(url: string, ref: string | null, subdir: string | null): Built {
  if (/[#?\s]/.test(url) || (ref && (!REF.test(ref) || ref.startsWith('-') || ref.includes('..'))) || (subdir && /[:#]/.test(subdir))) {
    return { reason: 'Adres ya da dal / etiket adı geçersiz.' };
  }
  const text = `${url}${ref || subdir ? `#${ref ?? ''}${subdir ? `:${subdir}` : ''}` : ''}`;
  try {
    const parsed = parsePluginSource(text);
    if (parsed.kind !== 'git' || parsed.url !== url || parsed.ref !== ref || parsed.subdir !== (subdir || null)) {
      return { reason: 'Adres geçersiz.' };
    }
    return { source: text };
  } catch {
    return { reason: 'Adres geçersiz: yalnız https:// git adresleri desteklenir.' };
  }
}

function pin(spec: Record<string, unknown>): { ref: string | null } | { reason: string } {
  if (spec.sha !== undefined) {
    return typeof spec.sha === 'string' && SHA.test(spec.sha) ? { ref: spec.sha } : { reason: 'sha geçersiz.' };
  }
  if (spec.ref === undefined) return { ref: null };
  return typeof spec.ref === 'string' && spec.ref ? { ref: spec.ref } : { reason: 'Dal / etiket adı geçersiz.' };
}

function sourceOf(raw: unknown, origin: PluginSource): Built {
  if (raw === undefined || raw === null) return { reason: 'Kaynak yok.' };
  if (typeof raw === 'string') {
    if (/^[a-z][a-z0-9+.-]*:\/\//i.test(raw) || /^[\w.-]+@[\w.-]+:/.test(raw)) {
      return { reason: 'Düz adres kaynağı desteklenmiyor (ssh, http ve diğerleri).' };
    }
    const rel = relPath(raw, true);
    if (rel === null) return { reason: 'Göreli yol "./" ile başlamalı ve listenin dışına çıkmamalı.' };
    if (origin.kind === 'folder') return { source: join(origin.path, rel) };
    return address(origin.url, origin.ref, [origin.subdir, rel].filter(Boolean).join('/') || null);
  }
  const spec = record(raw);
  if (!spec) return { reason: 'Kaynak biçimi anlaşılamadı.' };
  const kind = spec.source;
  if (kind !== 'github' && kind !== 'url' && kind !== 'git-subdir') {
    return {
      reason:
        kind === 'npm' || kind === 'command' || kind === 'archive'
          ? `"${kind}" kaynağı desteklenmiyor.`
          : 'Bu kaynak türü desteklenmiyor.',
    };
  }
  const pinned = pin(spec);
  if ('reason' in pinned) return pinned;
  let url: string | null;
  if (kind === 'github') url = githubUrl(spec.repo);
  else {
    const given = typeof spec.url === 'string' ? spec.url : null;
    // "owner/repo" is shorthand for GitHub in a git-subdir entry.
    url = given && kind === 'git-subdir' && !given.includes(':') ? githubUrl(given) : given;
    if (url && !/^https:\/\//i.test(url)) return { reason: 'Yalnız https:// git adresleri desteklenir.' };
  }
  if (!url) return { reason: kind === 'github' ? 'Depo adı "sahip/depo" biçiminde olmalı.' : 'Git adresi geçersiz.' };
  let subdir: string | null = null;
  if (kind === 'git-subdir') {
    subdir = relPath(spec.path, false) || null;
    if (!subdir) return { reason: 'Alt klasör yolu geçersiz.' };
  }
  return address(url, pinned.ref, subdir);
}

// "skills" / "commands" of a strict:false entry: a path or a list of them.
function pathsOf(value: unknown): string[] | null {
  if (value === undefined) return [];
  const list = Array.isArray(value) ? value : [value];
  if (list.length > MAX_PATHS) return null;
  const out: string[] = [];
  for (const entry of list) {
    const path = relPath(entry, false);
    if (!path) return null;
    out.push(path);
  }
  return out;
}

function extrasOf(entry: Record<string, unknown>): ListedExtra[] {
  const extras: ListedExtra[] = [];
  const names = (value: unknown) => {
    const found = record(value) ? Object.keys(record(value)!) : [];
    return cleanText(found.slice(0, 20).join(', '), 200) || 'tanım';
  };
  if (entry.hooks) extras.push({ kind: 'hook', detail: `Listede tanımlı hook: ${names(entry.hooks)}`, reason: 'çalıştırılmaz' });
  if (entry.mcpServers) {
    extras.push({ kind: 'mcp', detail: `Listede tanımlı MCP sunucusu: ${names(entry.mcpServers)}`, reason: 'desteklenmiyor: liste kaydındaki MCP tanımı alınmaz' });
  }
  if (entry.agents) extras.push({ kind: 'agent', detail: 'Listede tanımlı bot', reason: 'sonraki sürümde ayrı onayla' });
  if (entry.lspServers) extras.push({ kind: 'lsp', detail: 'Listede tanımlı LSP sunucusu', reason: 'çalıştırılmaz' });
  return extras;
}

export function parseMarketplace(text: string, origin: PluginSource): ParsedMarketplace {
  let root: unknown;
  try {
    root = JSON.parse(text.replace(/^\uFEFF/, ''));
  } catch {
    return refuse('Liste dosyası okunamadı: geçerli JSON değil.');
  }
  const file = record(root);
  if (!file || !Array.isArray(file.plugins)) return refuse('Liste dosyasında "plugins" dizisi yok.');

  const items: ListedPlugin[] = [];
  const seen = new Set<string>();
  let invalid = 0;
  const all = file.plugins as unknown[];
  for (const raw of all.slice(0, MAX_LIST_ENTRIES)) {
    const entry = record(raw);
    const name = cleanText(entry?.name, MAX_NAME);
    if (!entry || !name) {
      invalid++;
      continue;
    }
    const base = {
      name,
      description: cleanText(entry.description, MAX_DESCRIPTION),
      version: cleanText(entry.version, 64) || null,
      ...(cleanText(entry.category, MAX_CATEGORY) ? { category: cleanText(entry.category, MAX_CATEGORY).toLowerCase() } : {}),
      strict: entry.strict !== false,
      selection: null as string[] | null,
      extras: extrasOf(entry),
    };
    const no = (reason: string): ListedPlugin => ({ ...base, supported: false, reason });
    if (seen.has(name.toLocaleLowerCase('tr-TR'))) {
      items.push(no('Listede aynı ad iki kez geçiyor; ilki kullanılır.'));
      continue;
    }
    seen.add(name.toLocaleLowerCase('tr-TR'));

    const built = sourceOf(entry.source, origin);
    if (!('source' in built)) {
      items.push(no(built.reason));
      continue;
    }
    let selection: string[] | null = null;
    if (entry.strict === false && (entry.skills !== undefined || entry.commands !== undefined)) {
      const skills = pathsOf(entry.skills);
      const commands = pathsOf(entry.commands);
      if (!skills || !commands) {
        items.push(no('skills / commands yolları geçersiz.'));
        continue;
      }
      selection = [...skills, ...commands];
    }
    items.push({ ...base, selection, supported: true, source: built.source });
  }
  return {
    name: cleanText(file.name, MAX_NAME),
    items,
    omitted: Math.max(0, all.length - MAX_LIST_ENTRIES),
    invalid,
  };
}
