// H8.5c: bring skills and connections from Claude Code into Amadeus. Claude
// Code's own files are only read, never written. A secret value from them goes
// from the file to the secret store on the server and is never in a response,
// a log line or an error message.
import {
  BadRequestException,
  ConflictException,
  ForbiddenException,
  HttpException,
  Inject,
  Injectable,
  NotFoundException,
} from '@nestjs/common';
import { homedir } from 'node:os';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { skills } from '../db/schema';
import { readConnectionValues } from '../plugins/connection-values';
import type { ConnectionDescription } from '../plugins/plugin-mcp';
import { installedContent } from '../plugins/plugin-scan';
import { bodyView, sameTarget, type BodyView } from '../plugins/plugin-update';
import { nameToken } from '../plugins/skill-names';
import { authoredSkillContent, SkillsService } from '../skills/skills.service';
import {
  MAX_CONNECTIONS,
  MAX_SKILL_FOLDERS,
  readClaudeSettings,
  storedValue,
  type ClaudeRead,
  type ConnectionRead,
  type SkillRead,
  type SkippedEntry,
} from './claude-settings.reader';

export const CLAUDE_SETTINGS_OPTIONS = Symbol('CLAUDE_SETTINGS_OPTIONS');

export interface ClaudeSettingsOptions {
  // Tests give their own home; the real one is the person's.
  home?: string;
  protectedDirs?: string[];
}

export type SkillStatus = 'yeni' | 'ayni' | 'ad_cakisiyor';
export type ConnectionImportStatus = 'yeni' | 'var';

export interface SkillListing {
  id: string;
  name: string;
  description: string;
  chars: number;
  has_extra_files: boolean;
  warnings: string[];
  status: SkillStatus;
}

export interface ConnectionListing extends ConnectionDescription {
  id: string;
  scope: string;
  stored_fields: string[];
  status: ConnectionImportStatus;
}

export interface ClaudeSettingsListing {
  skills: SkillListing[];
  connections: ConnectionListing[];
  skipped: SkippedEntry[];
  truncated: boolean;
  digest: string;
}

export interface ImportItemResult {
  id: string;
  ok: boolean;
  skill_id?: string;
  name?: string;
  error?: string;
}

export interface ImportResult {
  skills: ImportItemResult[];
  connections: ImportItemResult[];
}

interface Caller {
  fromThisComputer?: boolean;
}

interface PlannedConnection {
  entry: ConnectionRead;
  values: Record<string, string>;
  stored: string[];
}

const CHANGED = 'Dosyalar değişti; listeyi yenile.';
const ALREADY = 'Zaten var.';
const FAILED = 'Eklenemedi.';

// What a skill is stored as: the same text the plugin install keeps, plus a
// pointer to the folder when it has files that do not come along.
const withExtraNote = (skill: SkillRead, name: string): string =>
  installedContent(skill.text, name, skill.description) +
  (skill.has_extra_files
    ? `\n\nBu becerinin ek dosyaları şu klasörde: ${JSON.stringify(skill.folder)}\n`
    : '');

// What create() stores for it.
const skillContent = (skill: SkillRead, name: string): string =>
  authoredSkillContent(name, skill.description, withExtraNote(skill, name));

// `<name>-2`, `-3`... until no stored name compares equal.
function freeName(taken: Set<string>, base: string): string {
  let name = base;
  for (let n = 2; taken.has(nameToken(name)); n++) name = `${base}-${n}`;
  return name;
}

function parseConnection(raw: string | null): unknown {
  try {
    return raw ? JSON.parse(raw) : null;
  } catch {
    return null;
  }
}

function plainObject(value: unknown, what: string): Record<string, unknown> {
  if (!value || typeof value !== 'object' || Array.isArray(value))
    throw new BadRequestException(`${what} nesne olmalı.`);
  return value as Record<string, unknown>;
}

function noExtraKeys(fields: Record<string, unknown>, allowed: string[]): void {
  const extra = Object.keys(fields).find((key) => !allowed.includes(key));
  if (extra)
    throw new BadRequestException(`Beklenmeyen alan: ${extra.slice(0, 60)}`);
}

@Injectable()
export class ClaudeSettingsService {
  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    private readonly skillsService: SkillsService,
    @Inject(CLAUDE_SETTINGS_OPTIONS)
    private readonly options: ClaudeSettingsOptions,
  ) {}

  private assertLocal(caller: Caller): void {
    if (caller.fromThisComputer !== true) {
      throw new ForbiddenException(
        'Claude Code ayarları yalnız bu bilgisayardaki uygulamadan okunabilir.',
      );
    }
  }

  private read(): Promise<ClaudeRead> {
    return readClaudeSettings({
      home: this.options.home ?? homedir(),
      protectedDirs: this.options.protectedDirs,
    });
  }

  private rows() {
    return this.db
      .select({
        name: skills.name,
        type: skills.type,
        content: skills.content,
        connection: skills.connection,
      })
      .from(skills)
      .all();
  }

  private skillStatus(
    skill: SkillRead,
    rows: ReturnType<ClaudeSettingsService['rows']>,
  ): SkillStatus {
    const same = rows.filter(
      (row) => nameToken(row.name) === nameToken(skill.name),
    );
    if (same.length === 0) return 'yeni';
    const content = skillContent(skill, skill.name);
    return same.some((row) => row.content === content)
      ? 'ayni'
      : 'ad_cakisiyor';
  }

  private connectionStatus(
    entry: ConnectionRead,
    rows: ReturnType<ClaudeSettingsService['rows']>,
  ): ConnectionImportStatus {
    if (!entry.analysis.build) return 'yeni';
    const built = entry.analysis.build({});
    return rows.some(
      (row) =>
        row.type === 'mcp' &&
        sameTarget(parseConnection(row.connection), built),
    )
      ? 'var'
      : 'yeni';
  }

  // Every value counts, not only the ones that look secret: a plugin's constants
  // are public, a person's own file is not. Only the names leave the server.
  private storedFields(entry: ConnectionRead): string[] {
    return entry.analysis.description.fields
      .filter((f) => storedValue(entry, f.name) !== null)
      .map((f) => f.name);
  }

  async list(caller: Caller): Promise<ClaudeSettingsListing> {
    this.assertLocal(caller);
    const found = await this.read();
    const rows = this.rows();
    return {
      skills: found.skills.map((skill) => ({
        id: skill.id,
        name: skill.name,
        description: skill.description,
        chars: skill.chars,
        has_extra_files: skill.has_extra_files,
        warnings: skill.warnings,
        status: this.skillStatus(skill, rows),
      })),
      connections: found.connections.map((entry) => ({
        ...entry.analysis.description,
        // The url is masked, this one is not.
        host: undefined,
        fields: entry.analysis.description.fields.map(({ name, secret }) => ({
          name,
          secret,
        })),
        id: entry.id,
        scope: entry.scope,
        stored_fields: this.storedFields(entry),
        status: this.connectionStatus(entry, rows),
      })),
      skipped: found.skipped,
      truncated: found.truncated,
      digest: found.digest,
    };
  }

  // The text a skill would be added with, as the plugin review shows it.
  async skillBody(
    id: string,
    caller: Caller,
  ): Promise<{ id: string } & BodyView> {
    this.assertLocal(caller);
    const skill = (await this.read()).skills.find((s) => s.id === id);
    if (!skill) throw new NotFoundException('Beceri bulunamadı.');
    return { id, ...bodyView(skillContent(skill, skill.name)) };
  }

  async importSelected(body: unknown, caller: Caller): Promise<ImportResult> {
    this.assertLocal(caller);
    const fields = plainObject(body, 'İstek gövdesi');
    noExtraKeys(fields, ['digest', 'skills', 'connections']);
    if (typeof fields.digest !== 'string' || !fields.digest)
      throw new BadRequestException('digest gerekli.');
    const skillIds = fields.skills ?? [];
    const connectionItems = fields.connections ?? [];
    if (
      !Array.isArray(skillIds) ||
      skillIds.some((id) => typeof id !== 'string')
    ) {
      throw new BadRequestException('skills metin listesi olmalı.');
    }
    if (!Array.isArray(connectionItems))
      throw new BadRequestException('connections liste olmalı.');
    if (
      skillIds.length > MAX_SKILL_FOLDERS ||
      connectionItems.length > MAX_CONNECTIONS
    ) {
      throw new BadRequestException('Çok fazla öğe seçildi.');
    }
    if (new Set(skillIds).size !== skillIds.length)
      throw new BadRequestException('Aynı beceri iki kez seçilmiş.');

    const found = await this.read();
    if (found.digest !== fields.digest) throw new ConflictException(CHANGED);

    const skillById = new Map(found.skills.map((s) => [s.id, s]));
    const chosenSkills = (skillIds as string[]).map((id) => {
      const skill = skillById.get(id);
      if (!skill) throw new BadRequestException('Bilinmeyen beceri.');
      return skill;
    });

    // Everything is checked before the first write: a bad request adds nothing.
    const connectionById = new Map(found.connections.map((c) => [c.id, c]));
    const seen = new Set<string>();
    const planned: PlannedConnection[] = connectionItems.map((raw) => {
      const item = plainObject(raw, 'Bağlantı öğesi');
      noExtraKeys(item, ['id', 'values', 'use_stored']);
      const entry =
        typeof item.id === 'string' ? connectionById.get(item.id) : undefined;
      if (!entry) throw new BadRequestException('Bilinmeyen bağlantı.');
      if (seen.has(entry.id))
        throw new BadRequestException('Aynı bağlantı iki kez seçilmiş.');
      seen.add(entry.id);
      const stored = item.use_stored ?? [];
      if (
        !Array.isArray(stored) ||
        stored.some((name) => typeof name !== 'string')
      ) {
        throw new BadRequestException('use_stored metin listesi olmalı.');
      }
      const values = readConnectionValues(
        entry.analysis.description,
        item.values,
      );
      const available = new Set(this.storedFields(entry));
      for (const name of stored as string[]) {
        if (!available.has(name))
          throw new BadRequestException(
            `Bu alan için dosyada değer yok: ${name.slice(0, 60)}`,
          );
        if (name in values)
          throw new BadRequestException(
            `Hem yazılan hem dosyadaki değer seçilmiş: ${name.slice(0, 60)}`,
          );
      }
      return { entry, values, stored: stored as string[] };
    });

    const result: ImportResult = { skills: [], connections: [] };
    for (const skill of chosenSkills)
      result.skills.push(await this.addSkill(skill));
    for (const plan of planned)
      result.connections.push(await this.addConnection(plan));
    return result;
  }

  private failure(id: string, error: unknown): ImportItemResult {
    // Only messages written in this backend; anything else may quote a value.
    return {
      id,
      ok: false,
      error: error instanceof HttpException ? error.message : FAILED,
    };
  }

  private async addSkill(skill: SkillRead): Promise<ImportItemResult> {
    try {
      const rows = this.rows();
      if (this.skillStatus(skill, rows) === 'ayni')
        return { id: skill.id, ok: false, error: ALREADY };
      const name = freeName(
        new Set(rows.map((r) => nameToken(r.name))),
        skill.name,
      );
      const created = await this.skillsService.create({
        name,
        description: skill.description,
        type: 'prompt',
        source: 'authored',
        tags: [],
        content: withExtraNote(skill, name),
      });
      return {
        id: skill.id,
        ok: true,
        skill_id: created.id,
        name: created.name,
      };
    } catch (error) {
      return this.failure(skill.id, error);
    }
  }

  private async addConnection({
    entry,
    values,
    stored,
  }: PlannedConnection): Promise<ImportItemResult> {
    try {
      const { description } = entry.analysis;
      if (!description.supported || !entry.analysis.build) {
        return {
          id: entry.id,
          ok: false,
          error: `Desteklenmiyor: ${description.reason ?? 'desteklenmiyor'}.`,
        };
      }
      const rows = this.rows();
      if (this.connectionStatus(entry, rows) === 'var')
        return { id: entry.id, ok: false, error: ALREADY };
      // The file's own value is copied here, on the server; the secret store
      // takes it from the connection and the row keeps only `$SECRET:`.
      // A field left out is empty, never the file's value unasked.
      const copied: Record<string, string> = Object.fromEntries(
        description.fields.map((f) => [f.name, '']),
      );
      for (const name of stored) copied[name] = storedValue(entry, name) ?? '';
      const connection = entry.analysis.build({ ...copied, ...values });
      if (connection.env) {
        connection.env = Object.fromEntries(
          Object.entries(connection.env).filter(([, value]) => value !== ''),
        );
      }
      const name = freeName(
        new Set(rows.map((r) => nameToken(r.name))),
        entry.server,
      );
      const created = await this.skillsService.create({
        name,
        description: `Claude Code'dan aktarıldı (${entry.scope})`,
        type: 'mcp',
        source: 'authored',
        tags: [],
        connection,
      });
      return {
        id: entry.id,
        ok: true,
        skill_id: created.id,
        name: created.name,
      };
    } catch (error) {
      return this.failure(entry.id, error);
    }
  }
}
