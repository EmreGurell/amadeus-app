/* eslint-disable no-control-regex -- control characters are exactly what these checks look for */
// H8.5c: read what Claude Code keeps on this computer (skills and MCP
// connections) without writing to it. Text only: nothing here runs a program.
// A secret value from the files is returned only inside `config`, which the
// service never puts in a response.
import { BadRequestException } from '@nestjs/common';
import { createHash, createHmac, randomBytes } from 'node:crypto';
import { constants } from 'node:fs';
import { lstat, open, readdir, realpath, stat } from 'node:fs/promises';
import { basename, dirname, isAbsolute, join, relative, sep } from 'node:path';
import { MAX_VALUE_CHARS } from '../plugins/connection-values';
import { analyzeServer, type Analysis } from '../plugins/plugin-mcp';
import { assertFolderAllowed, readRegularFile } from '../plugins/plugin-source';
import { MAX_TEXT_BYTES, scanPackage } from '../plugins/plugin-scan';

export const MAX_SKILL_FOLDERS = 300;
export const MAX_CLAUDE_JSON_BYTES = 5 * 1024 * 1024;
export const MAX_CONNECTIONS = 200;

export interface SkippedEntry {
  kind: 'skill' | 'connection';
  name: string;
  reason: string;
}

export interface SkillRead {
  id: string;
  name: string;
  description: string;
  chars: number;
  has_extra_files: boolean;
  warnings: string[];
  text: string;
  // The real folder (links resolved): where the skill's extra files are.
  folder: string;
}

export interface ConnectionRead {
  id: string;
  scope: string;
  server: string;
  config: Record<string, unknown>;
  analysis: Analysis;
}

export interface ClaudeRead {
  skills: SkillRead[];
  connections: ConnectionRead[];
  skipped: SkippedEntry[];
  truncated: boolean;
  digest: string;
}

export interface ReadOptions {
  home: string;
  // Places a linked skill folder may not be in (the backend's own data).
  protectedDirs?: string[];
}

// The digest is keyed per process: it proves "same files as the list I saw"
// and reveals nothing about a secret in them.
const DIGEST_KEY = randomBytes(32);

const record = (value: unknown): Record<string, unknown> =>
  value && typeof value === 'object' && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : {};

const inside = (root: string, path: string) => {
  const rel = relative(root, path);
  return (
    rel === '' ||
    !(rel === '..' || rel.startsWith(`..${sep}`) || isAbsolute(rel))
  );
};

const clip = (text: string, max: number) =>
  text.replace(/[\x00-\x1f\x7f]+/g, ' ').slice(0, max);

export function connectionId(scope: string, server: string): string {
  return createHash('sha256')
    .update(`${scope}\0${server}`)
    .digest('hex')
    .slice(0, 16);
}

// The home directory is shown as "~".
function shownScope(path: string, home: string): string {
  const safe = clip(path, 300);
  if (safe === home) return '~';
  return safe.startsWith(`${home}/`) ? `~${safe.slice(home.length)}` : safe;
}

async function readSkills(
  options: ReadOptions,
  skipped: SkippedEntry[],
): Promise<{ skills: SkillRead[]; truncated: boolean }> {
  const root = join(options.home, '.claude', 'skills');
  const names = await readdir(root).catch(() => [] as string[]);
  names.sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
  const realHome = await realpath(options.home).catch(() => options.home);
  // Trusted as a place only when it is where it says: a linked skills folder
  // gets the same check as any other linked folder.
  const realRoot = await realpath(root).catch(() => null);
  const ownRoot =
    realRoot === join(realHome, '.claude', 'skills') ? realRoot : null;
  const skills: SkillRead[] = [];
  let truncated = false;
  let looked = 0;

  for (const id of names) {
    if (id.startsWith('.')) continue;
    const path = join(root, id);
    const info = await lstat(path).catch(() => null);
    if (!info || (!info.isDirectory() && !info.isSymbolicLink())) continue;
    if (++looked > MAX_SKILL_FOLDERS) {
      truncated = true;
      break;
    }
    const skip = (reason: string) =>
      skipped.push({ kind: 'skill', name: clip(id, 100), reason });

    if (!(await stat(path).catch(() => null))?.isDirectory()) {
      skip(info.isSymbolicLink() ? 'bağ bozuk' : 'klasör değil');
      continue;
    }
    // Skill collections link <name>/SKILL.md to the real one, often further
    // down in the skills folder itself: what counts is where the file is.
    const file = await realpath(join(path, 'SKILL.md')).catch(() => null);
    if (!file) {
      skip('SKILL.md yok');
      continue;
    }
    const real = dirname(file);
    if (basename(file) !== 'SKILL.md') {
      skip('SKILL.md başka adlı bir dosyaya bağlı');
      continue;
    }
    if (!inside(realHome, real)) {
      skip('klasör ev dizininin dışında');
      continue;
    }
    if (!ownRoot || !inside(ownRoot, real)) {
      try {
        await assertFolderAllowed(real, realHome, options.protectedDirs ?? []);
      } catch {
        skip('bağlı klasör izin verilen bir yerde değil');
        continue;
      }
    }

    let data: Buffer;
    try {
      const read = await readRegularFile(file, MAX_TEXT_BYTES);
      if (!read) {
        skip('SKILL.md düzgün bir dosya değil');
        continue;
      }
      data = read.data;
    } catch (error) {
      skip(error instanceof BadRequestException ? 'çok büyük' : 'okunamadı');
      continue;
    }

    const scan = scanPackage(
      [{ path: `skills/${id}/SKILL.md`, executable: false, data }],
      [],
      id,
    );
    const item = scan.install[0];
    if (!item) {
      skip(scan.skipped[0]?.reason ?? 'okunamadı');
      continue;
    }
    // One readdir, no walk: the folder may hold gigabytes.
    const entries = await readdir(real).catch(() => [] as string[]);
    const text = data.toString('utf8');
    skills.push({
      id,
      name: item.name,
      description:
        item.description === `${scan.name} eklentisinden`
          ? 'Claude Code becerisi'
          : item.description,
      chars: item.chars,
      has_extra_files: entries.some((entry) => entry !== 'SKILL.md'),
      warnings: scan.warnings,
      text,
      folder: real,
    });
  }
  return { skills, truncated };
}

// A file read through one descriptor, bounded; null when it is not there.
async function readBounded(
  path: string,
  max: number,
): Promise<Buffer | 'large' | null> {
  const handle = await open(
    path,
    constants.O_RDONLY | constants.O_NONBLOCK,
  ).catch(() => null);
  if (!handle) return null;
  try {
    const info = await handle.stat();
    if (!info.isFile()) return null;
    if (info.size > max) return 'large';
    const data = Buffer.alloc(info.size);
    let at = 0;
    while (at < data.length) {
      const { bytesRead } = await handle.read(data, at, data.length - at, at);
      if (bytesRead === 0) break;
      at += bytesRead;
    }
    return data.subarray(0, at);
  } finally {
    await handle.close();
  }
}

// The query of an address often is the credential, in forms no pattern knows,
// and a connection keeps its address in plain text: such a one is not copied
// and its query is not shown.
function analyzeOwn(server: string, config: Record<string, unknown>): Analysis {
  const analysis = analyzeServer({ server, config }, []);
  const url = analysis.description.url;
  if (!url || !/[?#]/.test(url)) return analysis;
  return {
    description: {
      ...analysis.description,
      url: `${url.split(/[?#]/, 1)[0]}?…`,
      supported: false,
      reason:
        analysis.description.reason ??
        'adresin sorgu bölümü gizli değer olabilir; bağlantıyı elle ekle',
    },
  };
}

async function readConnections(
  options: ReadOptions,
  skipped: SkippedEntry[],
): Promise<{ connections: ConnectionRead[]; truncated: boolean }> {
  const file = await readBounded(
    join(options.home, '.claude.json'),
    MAX_CLAUDE_JSON_BYTES,
  ).catch(() => null);
  if (file === null) return { connections: [], truncated: false };
  if (file === 'large') {
    skipped.push({
      kind: 'connection',
      name: '.claude.json',
      reason: 'çok büyük',
    });
    return { connections: [], truncated: false };
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(file.toString('utf8'));
  } catch {
    // Never keep the parse error: its message can quote the file.
    skipped.push({
      kind: 'connection',
      name: '.claude.json',
      reason: 'okunamadı',
    });
    return { connections: [], truncated: false };
  }
  const root = record(parsed);
  const groups: [string, Record<string, unknown>][] = [
    ['genel', record(root.mcpServers)],
  ];
  for (const [path, project] of Object.entries(record(root.projects)).sort(
    ([a], [b]) => (a < b ? -1 : a > b ? 1 : 0),
  )) {
    groups.push([
      shownScope(path, options.home),
      record(record(project).mcpServers),
    ]);
  }

  const connections: ConnectionRead[] = [];
  let truncated = false;
  for (const [scope, servers] of groups) {
    for (const [server, value] of Object.entries(servers).sort(([a], [b]) =>
      a < b ? -1 : a > b ? 1 : 0,
    )) {
      if (connections.length >= MAX_CONNECTIONS) {
        truncated = true;
        break;
      }
      const config = record(value);
      connections.push({
        id: connectionId(scope, server),
        scope,
        server,
        config,
        analysis: analyzeOwn(server, config),
      });
    }
  }
  return { connections, truncated };
}

export async function readClaudeSettings(
  options: ReadOptions,
): Promise<ClaudeRead> {
  const skipped: SkippedEntry[] = [];
  const { skills, truncated: moreSkills } = await readSkills(options, skipped);
  const { connections, truncated: moreConnections } = await readConnections(
    options,
    skipped,
  );
  const digest = createHmac('sha256', DIGEST_KEY)
    .update(
      JSON.stringify([
        skills.map((s) => [
          s.id,
          s.folder,
          s.has_extra_files,
          createHash('sha256').update(s.text).digest('hex'),
        ]),
        connections.map((c) => [c.scope, c.server, c.config]),
        skipped,
        moreSkills || moreConnections,
      ]),
    )
    .digest('hex');
  return {
    skills,
    connections,
    skipped,
    truncated: moreSkills || moreConnections,
    digest,
  };
}

// The literal value a field has in the file; null for a "${VAR}" reference,
// a missing value or anything that is not text.
export function storedValue(
  connection: ConnectionRead,
  field: string,
): string | null {
  const { config } = connection;
  let value: unknown;
  if (connection.analysis.description.transport === 'http') {
    const header = record(config.headers)[field];
    // The connection keeps the token only, not the "Bearer " word.
    value =
      typeof header === 'string'
        ? header.replace(/^Bearer\s+/i, '')
        : undefined;
  } else {
    value = record(config.env)[field];
  }
  if (typeof value !== 'string' || value === '' || /\$\{[^}]*\}/.test(value))
    return null;
  // The same limits as a typed value (a leading $SECRET: would read as a reference).
  if (
    value.length > MAX_VALUE_CHARS ||
    /[\x00-\x1f\x7f]/.test(value) ||
    value.startsWith('$SECRET:')
  )
    return null;
  return value;
}
