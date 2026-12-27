// H8.2-1: inspect a plugin package, then install exactly what was inspected.
import {
  BadRequestException,
  ConflictException,
  Inject,
  Injectable,
  Logger,
  NotFoundException,
  type OnModuleInit,
} from '@nestjs/common';
import { eq, inArray, sql } from 'drizzle-orm';
import { createHash, randomBytes } from 'node:crypto';
import { chmod, lstat, mkdir, mkdtemp, readdir, rename, rm } from 'node:fs/promises';
import { homedir, tmpdir } from 'node:os';
import { basename, dirname, join } from 'node:path';
import { defaultDataDir } from '../db/data-dir';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import {
  agents,
  agentSkills,
  pluginMarketplaces,
  plugins,
  skills,
  type PluginMarketplaceRow,
  type PluginRow,
  type SkillRow,
} from '../db/schema';
import { authoredSkillContent, slugify, SkillsService } from '../skills/skills.service';
import {
  assertFolderAllowed,
  assertLocalRequest,
  cloneRepo,
  packageDigest,
  parsePluginSource,
  readPackage,
  readRegularFile,
  resolvePackageRoot,
  runGit,
  writePackage,
  type GitRunner,
  type PackageFile,
  type PluginSource,
} from './plugin-source';
import { MAX_LIST_BYTES, parseMarketplace, type ListedExtra, type ListedPlugin, type ParsedMarketplace } from './plugin-marketplace';
import { readConnectionValues } from './connection-values';
import { claimName, nameToken } from './skill-names';
import { analyzeServer, readServerDefs, type Analysis, type ConnectionDescription, type ConnectionStatus } from './plugin-mcp';
import {
  ALREADY_INSTALLED,
  installedContent,
  NOT_PART,
  scanPackage,
  selects,
  SENTENCE_PROGRAM,
  type InstallItem,
  type PackageSummary,
  type TrustLevel,
} from './plugin-scan';
import {
  bodyView,
  connectionShape,
  connectionSignature,
  lineDiff,
  sameTarget,
  type BodyView,
  type ConnectionShape,
  type LineDiff,
} from './plugin-update';

export const INSPECTION_TTL_MS = 60 * 60 * 1000;
const MAX_PENDING_INSPECTIONS = 5;

export const PLUGIN_OPTIONS = Symbol('PLUGIN_OPTIONS');

export interface PluginOptions {
  dir: string;
  git?: GitRunner;
  now?: () => number;
  dataDir?: string;
  home?: string;
  sizePollMs?: number;
}

// The directory holding the database; none for an in-memory one.
export function backendDataDir(): string | undefined {
  const db = process.env.AMADEUS_DASHBOARD_DB_PATH;
  if (db === ':memory:') return undefined;
  return db ? dirname(db) : defaultDataDir();
}

// Plugin files live beside the database.
export function defaultPluginsDir(): string {
  const data = backendDataDir();
  return data ? join(data, 'plugins') : join(tmpdir(), `amadeus-plugins-${process.pid}`);
}

export interface InspectResult extends PackageSummary {
  inspection_id: string;
  source: string;
  commit: string | null;
}

export interface PluginView {
  id: string;
  name: string;
  description: string;
  version: string | null;
  source: string;
  // The source as it is kept (H8.2-4: the gateway compares a bot's suggestion
  // with it; `source` above is a display line): the address or folder path,
  // the branch / tag / sha it was installed at, the folder inside the repository.
  source_url: string;
  source_ref: string | null;
  source_subdir: string | null;
  commit: string | null;
  // H8.2-5a: the list entry it was installed from, if any.
  marketplace_plugin: string | null;
  trust: TrustLevel;
  skill_count: number;
  // H8.2-2: MCP servers the package declares, and how many were added.
  connections: { total: number; added: number };
  active: boolean;
  cleanup_failed: boolean;
  // An update died half way: a part the installed package does not have is
  // still there. "Güncellemeyi denetle" finishes it.
  unfinished_update: boolean;
  created_at: Date;
}

// H8.2-4: names and ids of an installed plugin, for the gateway to tell the
// model what was installed. No description, no content, no MCP connections.
export interface PluginSummaryView {
  id: string;
  name: string;
  active: boolean;
  source_url: string;
  source_ref: string | null;
  source_subdir: string | null;
  // H8.2-5a: the list entry it was installed from; null = the whole repository.
  marketplace_plugin: string | null;
  skills: { id: string; name: string; kind: 'skill' | 'command'; assigned_to: string[] }[];
}

export interface ConnectionView extends ConnectionDescription {
  status: ConnectionStatus;
  // For a connection waiting for approval: may its secrets follow it to the
  // new definition (is the target the same)?
  keeps_secrets?: boolean;
}

export interface UpdateCheck {
  status: 'guncel' | 'sabit' | 'degisti';
  message?: string;
  update_id?: string;
  from: { commit: string | null; version: string | null };
  to?: { commit: string | null; version: string | null };
  trust_from: TrustLevel;
  trust_to?: TrustLevel;
  changed: (LineDiff & { kind: string; name: string; edited_locally: boolean })[];
  added: ({ kind: string; name: string; description: string } & BodyView)[];
  removed: { kind: string; name: string; assigned_to: string[] }[];
  connections: {
    server: string;
    change: 'yeni' | 'kaldirildi' | 'degisti';
    old?: ConnectionShape;
    new?: ConnectionShape;
    has_connection: boolean;
    keeps_secrets?: boolean;
  }[];
  skipped_changes: { change: 'yeni' | 'kaldirildi'; kind: string; name: string; detail: string; reason: string }[];
  warnings: string[];
  // Items (changed or new) of which something stayed unseen.
  not_fully_shown_count: number;
}

// H8.2-5a: what the screen gets of a list. No selection, no address of an
// entry: the client only ever names a list and an entry.
export interface MarketplaceView {
  id: string;
  name: string;
  source: string;
  source_url: string;
  source_ref: string | null;
  source_subdir: string | null;
  commit: string | null;
  plugin_count: number;
  omitted: number;
  invalid: number;
  created_at: Date;
  refreshed_at: Date;
  plugins: {
    name: string;
    description: string;
    version: string | null;
    category?: string;
    status: 'kurulu' | 'kurulabilir' | 'desteklenmiyor';
    reason?: string;
    installed_plugin_id?: string;
    // H8.2-5b: the name of ANOTHER installed plugin that already holds every
    // part of this entry (status is then kurulu, with no installed_plugin_id).
    covered_by?: string;
    extras: ListedExtra[];
  }[];
}

// What a list entry adds to an inspection (or an update check of its plugin).
interface StageListed {
  plugin: string;
  name: string;
  description: string;
  version: string | null;
  selection: string[] | null;
  extras: ListedExtra[];
}

const MAX_MARKETPLACES = 50;
const LISTED_MARK = 'Listede tanımlı';

interface Inventory {
  install: InstallItem[];
  skipped: PackageSummary['skipped'];
  warnings: string[];
}

interface UpdatePlan {
  changed: {
    skill: SkillRow;
    kind: string;
    description: string;
    content: string;
    diff: LineDiff;
    edited_locally: boolean;
  }[];
  added: { item: InstallItem; name: string; content: string; body: BodyView }[];
  removed: { skill: SkillRow; kind: string; assigned_to: string[] }[];
  connections: {
    server: string;
    change: 'yeni' | 'kaldirildi' | 'degisti';
    old?: ConnectionShape;
    new?: ConnectionShape;
    has_connection: boolean;
    keeps_secrets?: boolean;
    skillId?: string;
  }[];
  skipped_changes: UpdateCheck['skipped_changes'];
  warnings: string[];
}

// What a check shows, from the plan alone. An update compares this very view
// of the plan it is about to apply with the one the user was shown.
function planView(plan: UpdatePlan) {
  const changed = plan.changed.map((c) => ({ kind: c.kind, name: c.skill.name, ...c.diff, edited_locally: c.edited_locally }));
  const added = plan.added.map((a) => ({ kind: a.item.kind, name: a.name, description: a.item.description, ...a.body }));
  return {
    changed,
    added,
    removed: plan.removed.map((r) => ({ kind: r.kind, name: r.skill.name, assigned_to: r.assigned_to })),
    connections: plan.connections.map(({ server, change, old, new: now, has_connection, keeps_secrets }) => ({
      server,
      change,
      ...(old ? { old } : {}),
      ...(now ? { new: now } : {}),
      has_connection,
      ...(keeps_secrets !== undefined ? { keeps_secrets } : {}),
    })),
    skipped_changes: plan.skipped_changes,
    warnings: plan.warnings,
    not_fully_shown_count: changed.filter((c) => c.not_fully_shown).length + added.filter((a) => a.not_fully_shown).length,
  };
}

const fingerprint = (value: unknown) => createHash('sha256').update(JSON.stringify(value)).digest('hex');
const describe = (error: unknown) => (error instanceof Error ? error.message : 'bilinmeyen hata').slice(0, 200);

const MCP_MARK = 'mcp:';
const PACKAGE_CHANGED = 'Saklı paket değişmiş; eklentiyi kaldırıp yeniden kur.';
const OLD_FORMAT = 'Bu eklenti eski biçimde kurulmuş; kaldırıp yeniden kur.';
const UPDATE_GONE = 'Denetim bulunamadı ya da süresi doldu; yeniden denetle.';
const CHANGED_SINCE_CHECK = 'Eklenti denetimden sonra değişti; yeniden denetle.';
const BAD_SOURCE = 'Kayıtlı kaynak geçersiz; eklentiyi kaldırıp yeniden kur.';
const FULL_SHA = /^([0-9a-f]{40}|[0-9a-f]{64})$/i;

// What an inspection answers with: each part also carries its shown text.
export interface ShownInspectResult extends Omit<InspectResult, 'install'> {
  install: (InstallItem & BodyView)[];
}

interface Inspection {
  result: InspectResult;
  bodies: Map<string, BodyView>;
  digest: string;
  source: PluginSource;
  // Set for the fresh copy an update check staged: it can only update that
  // plugin, from that installed state, and never installs as a new one.
  forPlugin?: string;
  baseDigest?: string;
  // H8.2-5a: set when it comes from a list entry.
  marketplacePlugin?: string | null;
  selection?: string[] | null;
  // What the check saw: the plugin's state and the plan it showed.
  stateSig?: string;
  planSig?: string;
  expiresAt: number;
  timer: NodeJS.Timeout;
}

// Stored files are a record only, so they are written once and locked.
async function setWritable(path: string, writable: boolean): Promise<void> {
  const info = await lstat(path).catch(() => null);
  if (!info || info.isSymbolicLink()) return;
  if (info.isDirectory()) {
    if (writable) await chmod(path, 0o700);
    for (const name of await readdir(path)) await setWritable(join(path, name), writable);
    if (!writable) await chmod(path, 0o500);
  } else {
    await chmod(path, writable ? 0o600 : 0o400);
  }
}

async function removeTree(path: string): Promise<void> {
  await setWritable(path, true);
  await rm(path, { recursive: true, force: true });
}

@Injectable()
export class PluginsService implements OnModuleInit {
  private readonly logger = new Logger(PluginsService.name);
  private readonly inspections = new Map<string, Inspection>();
  private inspecting = false;
  private readonly updating = new Set<string>();
  private readonly git: GitRunner;
  private readonly now: () => number;

  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    private readonly skillsService: SkillsService,
    @Inject(PLUGIN_OPTIONS) private readonly options: PluginOptions,
  ) {
    this.git = options.git ?? runGit;
    this.now = options.now ?? Date.now;
  }

  private get stagingDir(): string {
    return join(this.options.dir, 'staging');
  }

  // A start-up step that fails is logged and skipped: a stray file system or
  // database error must never keep the backend from starting.
  private async safely(what: string, step: () => unknown): Promise<void> {
    try {
      await step();
    } catch (error) {
      this.logger.warn(`Eklenti açılış temizliği (${what}) atlandı: ${describe(error)}`);
    }
  }

  // Inspections are held in memory, so anything staged before a restart is dead.
  async onModuleInit(): Promise<void> {
    for (const inspection of this.inspections.values()) clearTimeout(inspection.timer);
    this.inspections.clear();
    await this.safely('hazırlık dizini', () => rm(this.stagingDir, { recursive: true, force: true }));
    await this.safely('eski sürüm klasörleri', () => this.cleanFolders());
    // The only database write at start-up: an old row learns its package
    // path, and only when the package proves the match. No row, setting,
    // assignment or secret is ever removed or changed here.
    await this.safely('skill yolları', async () => {
      for (const row of this.db.select().from(plugins).all()) {
        try {
          await this.ensureSkillPaths(row);
        } catch {
          // Unmappable rows are refused when an update is asked for.
        }
      }
    });
  }

  // A folder with no database row is never removed (it may be the only copy
  // of something); it is only reported. For a plugin that has a row, a
  // version folder other than the installed one goes, and only when the
  // installed one reads back as what the database says.
  private async cleanFolders(): Promise<void> {
    const rows = new Map(this.db.select().from(plugins).all().map((row) => [row.id, row]));
    for (const entry of await readdir(this.options.dir, { withFileTypes: true }).catch(() => [])) {
      if (!entry.isDirectory() || !/^[a-z0-9-]*-[0-9a-f]{6}$/.test(entry.name)) continue;
      await this.safely(`klasör ${entry.name}`, async () => {
        const home = join(this.options.dir, entry.name);
        const row = rows.get(entry.name);
        if (!row) {
          this.logger.warn(`Eklenti klasörü ${entry.name}: veritabanında kaydı yok; silinmedi.`);
          return;
        }
        const inside = await readdir(home);
        // H8.2-3: an update that died leaves two versions side by side. The
        // database says which one is the installed one; only the other goes,
        // and only when the installed one reads back as what the database says.
        if (!(await this.verified(row))) {
          this.logger.warn(`Eklenti ${row.id}: mevcut sürüm doğrulanamadı; eski sürüm klasörleri silinmedi.`);
          return;
        }
        const current = row.commit_sha ?? row.content_digest;
        for (const name of inside) {
          if (FULL_SHA.test(name) && name !== current) await removeTree(join(home, name));
        }
      });
    }
  }

  async inspect(input: unknown, request: { fromThisComputer?: boolean } = {}): Promise<ShownInspectResult> {
    const source = parsePluginSource(input);
    if (source.kind === 'folder') assertLocalRequest(request.fromThisComputer === true);
    if (this.inspecting) throw new ConflictException('Başka bir inceleme sürüyor.');
    this.inspecting = true;
    try {
      const { result, bodies } = await this.stage(source);
      // The text each part would be installed with, as shown (masked, cut).
      // It is part of the answer only; it is never stored with the inventory.
      return {
        ...result,
        install: result.install.map((item) => ({ ...item, ...bodies.get(item.path)! })),
      };
    } finally {
      this.inspecting = false;
    }
  }

  private async stage(source: PluginSource, forPlugin?: { id: string; digest: string }, listed?: StageListed): Promise<Inspection> {
    if (source.kind === 'folder') {
      const protectedDirs = [this.options.dir, ...(this.options.dataDir ? [this.options.dataDir] : [])];
      await assertFolderAllowed(source.path, this.options.home ?? homedir(), protectedDirs);
    }
    await mkdir(this.stagingDir, { recursive: true, mode: 0o700 });
    const work = await mkdtemp(join(this.stagingDir, 'i-'));
    const id = basename(work);
    try {
      let commit: string | null = null;
      let root: string;
      if (source.kind === 'git') {
        const checkout = join(work, 'checkout');
        commit = await cloneRepo(source, checkout, this.git, this.options.sizePollMs);
        root = await resolvePackageRoot(checkout, source.subdir);
      } else {
        root = await resolvePackageRoot(source.path, null);
      }
      const { files, links } = await readPackage(root);
      const fallback =
        source.kind === 'git'
          ? (source.subdir ?? new URL(source.url).pathname).split('/').filter(Boolean).pop()?.replace(/\.git$/, '')
          : basename(source.path);
      const summary = this.withoutInstalled(
        this.withListed(scanPackage(files, links, fallback ?? '', listed?.selection ?? null), listed),
        source,
        listed?.plugin ?? null,
        forPlugin?.id,
      );
      await writePackage(join(work, 'tree'), files);
      await rm(join(work, 'checkout'), { recursive: true, force: true });

      const result: InspectResult = { inspection_id: id, source: source.label, commit, ...summary };
      const texts = new Map(files.map((f) => [f.path, f.data.toString('utf8')]));
      const bodies = new Map(
        summary.install.map((item) => [item.path, bodyView(installedContent(texts.get(item.path) ?? '', item.name, item.description))]),
      );
      const timer = setTimeout(() => void this.discard(id), INSPECTION_TTL_MS);
      timer.unref();
      const staged: Inspection = {
        result,
        bodies,
        digest: packageDigest(files),
        source,
        forPlugin: forPlugin?.id,
        baseDigest: forPlugin?.digest,
        marketplacePlugin: listed?.plugin ?? null,
        selection: listed?.selection ?? null,
        expiresAt: this.now() + INSPECTION_TTL_MS,
        timer,
      };
      this.inspections.set(id, staged);
      // Insertion order: the first key is the oldest.
      while (this.inspections.size > MAX_PENDING_INSPECTIONS) await this.discard(this.inspections.keys().next().value!);
      return staged;
    } catch (error) {
      await rm(work, { recursive: true, force: true });
      if (error instanceof BadRequestException) throw error;
      throw new BadRequestException('Paket okunamadı.');
    }
  }

  private async discard(id: string): Promise<void> {
    const inspection = this.inspections.get(id);
    if (!inspection) return;
    clearTimeout(inspection.timer);
    this.inspections.delete(id);
    await rm(join(this.stagingDir, id), { recursive: true, force: true });
  }

  async install(inspectionId: unknown) {
    // Only ids this process issued ever reach the file system.
    const inspection = typeof inspectionId === 'string' ? this.inspections.get(inspectionId) : undefined;
    // A staged update copy is not an install.
    if (!inspection || inspection.forPlugin) throw new NotFoundException('İnceleme bulunamadı ya da süresi doldu; yeniden incele.');
    const id = inspection.result.inspection_id;
    if (this.now() > inspection.expiresAt) {
      await this.discard(id);
      throw new NotFoundException('İncelemenin süresi doldu; yeniden incele.');
    }
    // Claimed before the first await: one inspection installs at most once.
    clearTimeout(inspection.timer);
    this.inspections.delete(id);

    const work = join(this.stagingDir, id);
    try {
      return await this.installStaged(inspection, join(work, 'tree'));
    } finally {
      await rm(work, { recursive: true, force: true });
    }
  }

  private async installStaged(inspection: Inspection, tree: string) {
    const { result, digest, source } = inspection;
    if (result.install.length === 0) throw new BadRequestException('Bu pakette kurulacak skill ya da komut yok.');
    // The content installed is the very bytes the digest was checked over.
    const changed = () => new BadRequestException('Paket incelemeden sonra değişmiş; yeniden incele.');
    const { files, links } = await readPackage(tree).catch(() => {
      throw changed();
    });
    if (links.length > 0 || packageDigest(files) !== digest) throw changed();
    const byPath = new Map(files.map((f) => [f.path, f.data.toString('utf8')]));

    const sourceUrl = source.kind === 'git' ? source.url : source.path;
    const subdir = source.kind === 'git' ? source.subdir : null;
    const ref = source.kind === 'git' ? source.ref : null;
    const assertNew = () => {
      const same = this.db
        .select()
        .from(plugins)
        .where(eq(plugins.source_url, sourceUrl))
        .all()
        .some(
          (row) =>
            row.source_subdir === subdir &&
            row.marketplace_plugin === (inspection.marketplacePlugin ?? null) &&
            // A list entry is the same plugin whatever commit the source is at;
            // an address install keeps the commit / digest rule.
            (inspection.marketplacePlugin
              ? (row.source_ref ?? null) === ref
              : result.commit
                ? row.commit_sha === result.commit
                : row.content_digest === digest),
        );
      if (same) throw new ConflictException('Bu eklenti zaten kurulu.');
    };
    assertNew();

    const pluginId = `${slugify(result.name)}-${randomBytes(3).toString('hex')}`;
    const home = join(this.options.dir, pluginId);
    const stored = join(home, result.commit ?? digest);
    await mkdir(home, { recursive: true, mode: 0o700 });
    await rename(tree, stored);

    const skillIds: string[] = [];
    try {
      this.db.transaction((tx) => {
        assertNew();
        // Another plugin may have taken a part since the inspection.
        const owners = this.installedPaths(source, inspection.marketplacePlugin ?? null);
        if (result.install.some((item) => owners.has(item.path))) {
          throw new ConflictException('Bir parça başka bir eklentiyle kuruldu; yeniden incele.');
        }
        const now = new Date(this.now());
        const { inspection_id: _, ...inventory } = result;
        tx.insert(plugins)
          .values({
            id: pluginId,
            name: result.name,
            description: result.description,
            version: result.version,
            source_url: sourceUrl,
            source_subdir: subdir,
            source_ref: source.kind === 'git' ? source.ref : null,
            marketplace_plugin: inspection.marketplacePlugin ?? null,
            selection: inspection.selection ? JSON.stringify(inspection.selection) : null,
            commit_sha: result.commit,
            content_digest: digest,
            inventory: JSON.stringify(inventory),
            trust: result.trust,
            active: true,
            created_at: now,
          })
          .run();
        const taken = new Set(tx.select({ name: skills.name }).from(skills).all().map((r) => nameToken(r.name)));
        for (const item of result.install) {
          const name = claimName(taken, result.name, item.name);
          const skillId = `${slugify(name)}-${randomBytes(3).toString('hex')}`;
          tx.insert(skills)
            .values({
              id: skillId,
              name,
              description: item.description,
              type: 'prompt',
              source: 'authored',
              tags: '[]',
              content: installedContent(byPath.get(item.path)!, name, item.description),
              plugin_id: pluginId,
              // H8.2-3: which file of the package this row came from.
              source_path: item.path,
              created_at: now,
              updated_at: now,
            })
            .run();
          skillIds.push(skillId);
        }
      });
    } catch (error) {
      await removeTree(home);
      throw error;
    }
    await setWritable(stored, false);
    // A part the gateway missed is loaded from here when the gateway starts.
    let unsynced = 0;
    for (const skillId of skillIds) {
      if (!(await this.skillsService.publish(skillId)).gateway_synced) unsynced++;
    }
    const commands = result.install.filter((item) => item.kind === 'command').length;
    return {
      plugin: this.view(this.getRow(pluginId)),
      skills_installed: skillIds.length - commands,
      commands_installed: commands,
      unsynced,
    };
  }

  // Reads only: the stored rows, never the plugin's source.
  summary(id: string): PluginSummaryView {
    const row = this.getRow(id);
    const own = this.skillsOf(row.id).filter((skill) => skill.type === 'prompt');
    const assigned = new Map<string, string[]>();
    if (own.length > 0) {
      const links = this.db
        .select({ skill_id: agentSkills.skill_id, agent_id: agentSkills.agent_id })
        .from(agentSkills)
        .where(inArray(agentSkills.skill_id, own.map((skill) => skill.id)))
        .all();
      for (const link of links) assigned.set(link.skill_id, [...(assigned.get(link.skill_id) ?? []), link.agent_id]);
    }
    return {
      id: row.id,
      name: row.name,
      active: row.active,
      source_url: row.source_url,
      source_ref: row.source_ref,
      source_subdir: row.source_subdir,
      marketplace_plugin: row.marketplace_plugin,
      skills: own.map((skill) => ({
        id: skill.id,
        name: skill.name,
        kind: skill.source_path?.startsWith('commands/') ? 'command' : 'skill',
        assigned_to: assigned.get(skill.id) ?? [],
      })),
    };
  }

  async list(): Promise<PluginView[]> {
    const views: PluginView[] = [];
    for (const row of this.db.select().from(plugins).all()) views.push(this.view(row, await this.hasUnfinishedUpdate(row)));
    return views;
  }

  // Parts left over by an update that died: a row that names a file or server
  // the verified stored package does not have. Not verifiable, no note.
  private async hasUnfinishedUpdate(row: PluginRow): Promise<boolean> {
    try {
      const files = await this.storedPackage(row);
      const paths = new Set(scanPackage(files, [], row.name).install.map((item) => item.path));
      const servers = new Set(readServerDefs(files).map((def) => def.server));
      return this.skillsOf(row.id).some((skill) => {
        if (!skill.source_path) return false;
        return skill.type === 'mcp'
          ? skill.source_path.startsWith(MCP_MARK) && !servers.has(skill.source_path.slice(MCP_MARK.length))
          : !paths.has(skill.source_path);
      });
    } catch {
      return false;
    }
  }

  async setActive(id: string, active: unknown): Promise<PluginView> {
    if (typeof active !== 'boolean') throw new BadRequestException('active true ya da false olmalı');
    this.getRow(id);
    this.db.update(plugins).set({ active }).where(eq(plugins.id, id)).run();
    for (const skill of this.skillsOf(id)) {
      // A skill waiting for cleanup stays off.
      // Nor does a connection waiting for its new definition to be approved.
      if (skill.cleanup_failed || (active && skill.needs_reapproval)) continue;
      await this.skillsService.update(skill.id, { active });
    }
    return this.view(this.getRow(id));
  }

  async remove(id: string): Promise<{ status: 'deleted' | 'cleanup_failed' }> {
    this.getRow(id);
    let clean = true;
    for (const skill of this.skillsOf(id)) {
      if (!(await this.skillsService.removeWithCleanup(skill.id))) clean = false;
    }
    if (!clean) {
      this.db.update(plugins).set({ active: false }).where(eq(plugins.id, id)).run();
      return { status: 'cleanup_failed' };
    }
    await removeTree(join(this.options.dir, id));
    this.db.delete(plugins).where(eq(plugins.id, id)).run();
    return { status: 'deleted' };
  }

  // The package as it is on disk now, only if it is still the one installed.
  private async storedPackage(row: PluginRow) {
    const dir = join(this.options.dir, row.id, row.commit_sha ?? row.content_digest);
    const read = await readPackage(dir).catch(() => null);
    if (!read || read.links.length > 0 || packageDigest(read.files) !== row.content_digest) {
      throw new BadRequestException(PACKAGE_CHANGED);
    }
    return read.files;
  }

  // A connection row remembers its server in source_path.
  private addedServers(pluginId: string): Map<string, string> {
    const added = new Map<string, string>();
    for (const skill of this.skillsOf(pluginId)) {
      if (skill.type === 'mcp' && skill.source_path?.startsWith(MCP_MARK)) {
        added.set(skill.source_path.slice(MCP_MARK.length), skill.id);
      }
    }
    return added;
  }

  async connections(id: string): Promise<ConnectionView[]> {
    const row = this.getRow(id);
    const files = await this.storedPackage(row);
    const added = this.addedServers(id);
    const waiting = new Set(this.skillsOf(id).filter((skill) => skill.needs_reapproval).map((skill) => skill.id));
    const rows = new Map(this.skillsOf(id).map((skill) => [skill.id, skill]));
    return readServerDefs(files).map((def) => {
      const analysis = analyzeServer(def, files);
      const { description } = analysis;
      const skillId = added.get(def.server);
      const status: ConnectionStatus = skillId
        ? waiting.has(skillId)
          ? 'yeniden_onay'
          : 'eklendi'
        : description.supported
          ? 'eklenmedi'
          : 'desteklenmiyor';
      return {
        ...description,
        status,
        ...(status === 'yeniden_onay' ? { keeps_secrets: this.keepsSecrets(rows.get(skillId!), analysis) } : {}),
      };
    });
  }

  // Adds one server as an ordinary type=mcp connection. Nothing is started or
  // tried, and no agent gets it.
  async addConnection(id: string, body: { server?: unknown; values?: unknown }, request: { fromThisComputer?: boolean } = {}) {
    const row = this.getRow(id);
    if (!row.active) throw new BadRequestException('Eklenti devre dışı; önce etkinleştir.');
    const files = await this.storedPackage(row);
    const server = body?.server;
    const def = typeof server === 'string' ? readServerDefs(files).find((d) => d.server === server) : undefined;
    if (!def) throw new BadRequestException('Bilinmeyen sunucu.');
    const analysis = analyzeServer(def, files);
    const { description } = analysis;
    if (!description.supported || !analysis.build) {
      throw new BadRequestException(`Bu sunucu eklenemez: ${description.reason ?? 'desteklenmiyor'}.`);
    }
    if (description.transport === 'stdio' && request.fromThisComputer !== true) {
      throw new BadRequestException('Komut çalıştıran bağlantı yalnız bu bilgisayardaki uygulamadan eklenebilir.');
    }

    const connection = analysis.build(this.readValues(description, body.values));

    // No await from this check to the insert inside create(): two requests
    // cannot both pass it.
    if (this.addedServers(id).has(def.server)) throw new ConflictException('Bu bağlantı zaten eklendi.');
    const taken = new Set(this.db.select({ name: skills.name }).from(skills).all().map((r) => nameToken(r.name)));
    let name = `${row.name}:${def.server}`;
    for (let n = 2; taken.has(nameToken(name)); n++) name = `${row.name}:${def.server}-${n}`;
    return this.skillsService.create(
      {
        name,
        description: `${row.name} eklentisinden bağlantı: ${def.server}`,
        type: 'mcp',
        source: 'authored',
        source_path: `${MCP_MARK}${def.server}`,
        tags: [],
        connection,
      },
      { pluginId: id },
    );
  }

  // --- H8.2-5a: plugin lists ---

  // The request body of POST /plugins/inspect: an address, or a list entry by
  // name. The client never sends a source or a selection with an entry.
  async inspectRequest(body: unknown, request: { fromThisComputer?: boolean } = {}): Promise<ShownInspectResult> {
    const fields = body && typeof body === 'object' && !Array.isArray(body) ? (body as Record<string, unknown>) : null;
    if (!fields) throw new BadRequestException('İstek gövdesi nesne olmalı.');
    const keys = Object.keys(fields);
    if ('source' in fields) {
      if (keys.length > 1) throw new BadRequestException('Beklenmeyen alan: yalnız source gönderilir.');
      return this.inspect(fields.source, request);
    }
    if (keys.some((key) => key !== 'marketplace_id' && key !== 'plugin')) {
      throw new BadRequestException('Beklenmeyen alan: yalnız marketplace_id ve plugin gönderilir.');
    }
    if (typeof fields.marketplace_id !== 'string' || typeof fields.plugin !== 'string' || !fields.plugin) {
      return this.inspect(undefined, request);
    }
    return this.inspectListed(fields.marketplace_id, fields.plugin, request);
  }

  async installRequest(body: unknown) {
    const fields = body && typeof body === 'object' && !Array.isArray(body) ? (body as Record<string, unknown>) : {};
    if (Object.keys(fields).some((key) => key !== 'inspection_id')) {
      throw new BadRequestException('Beklenmeyen alan: yalnız inspection_id gönderilir.');
    }
    return this.install(fields.inspection_id);
  }

  private async inspectListed(marketplaceId: string, pluginName: string, request: { fromThisComputer?: boolean }) {
    const row = this.getMarketplace(marketplaceId);
    const entry = this.entriesOf(row).items.find((item) => item.name === pluginName);
    if (!entry) throw new NotFoundException('Bu eklenti listede yok; listeyi yenile.');
    if (!entry.supported || !entry.source) throw new BadRequestException(`Bu eklenti kurulamaz: ${entry.reason ?? 'desteklenmiyor'}`);
    // What the database holds is not trusted to still be a source or a selection.
    const source = this.listedSource(entry);
    if (source.kind === 'folder') assertLocalRequest(request.fromThisComputer === true);
    const selection = entry.selection;
    if (selection !== null && !(Array.isArray(selection) && selection.every((path) => typeof path === 'string' && !!path && !path.startsWith('/') && !path.split('/').includes('..')))) {
      throw new BadRequestException('Listedeki kayıt geçersiz; listeyi yenile.');
    }
    if (this.inspecting) throw new ConflictException('Başka bir inceleme sürüyor.');
    this.inspecting = true;
    try {
      const { result, bodies } = await this.stage(source, undefined, {
        plugin: entry.name,
        name: entry.name,
        description: entry.description,
        version: entry.version,
        selection,
        extras: Array.isArray(entry.extras) ? entry.extras : [],
      });
      return { ...result, install: result.install.map((item) => ({ ...item, ...bodies.get(item.path)! })) };
    } finally {
      this.inspecting = false;
    }
  }

  private listedSource(entry: ListedPlugin): PluginSource {
    try {
      return parsePluginSource(entry.source);
    } catch {
      throw new BadRequestException('Listedeki kaynak geçersiz; listeyi yenile.');
    }
  }

  // What an entry adds to the inspection: its name, description and version
  // where the package has none, and the hook / MCP / agent definitions it
  // carries, which are listed and never installed.
  private withListed(summary: PackageSummary, listed?: StageListed): PackageSummary {
    if (!listed) return summary;
    let trust = summary.trust;
    const skipped = [...summary.skipped];
    for (const extra of listed.extras) {
      skipped.push({ kind: extra.kind, name: extra.kind, detail: extra.detail, reason: extra.reason });
      if (extra.kind === 'hook' || extra.kind === 'lsp') trust = 'desteklenmeyen';
      else if (extra.kind === 'mcp' && trust === 'talimat') trust = 'program';
    }
    const sentences = trust !== 'talimat' && summary.trust === 'talimat' ? [SENTENCE_PROGRAM, ...summary.sentences.slice(1)] : summary.sentences;
    return {
      ...summary,
      name: listed.name,
      description: summary.description || listed.description,
      version: summary.version ?? listed.version,
      trust,
      skipped,
      sentences,
    };
  }

  // Package path -> the plugin that already installed it, among plugins from
  // the same source. A plugin with the same list entry at the same ref is not
  // one of them: installing it twice is refused as "already installed". The
  // same path at another ref still counts (the skill would be there twice), and
  // the owner is named with that ref.
  private installedPaths(source: PluginSource, marketplacePlugin: string | null, selfId?: string): Map<string, string> {
    const url = source.kind === 'git' ? source.url : source.path;
    const subdir = source.kind === 'git' ? source.subdir : null;
    const ref = source.kind === 'git' ? source.ref : null;
    const owners = new Map<string, string>();
    for (const row of this.db.select().from(plugins).where(eq(plugins.source_url, url)).all()) {
      if (row.id === selfId || row.source_subdir !== subdir) continue;
      const sameRef = (row.source_ref ?? null) === ref;
      if (row.marketplace_plugin === marketplacePlugin && (marketplacePlugin === null || sameRef)) continue;
      const label = sameRef ? row.name : `${row.name} (${row.source_ref ?? 'varsayılan dal'})`;
      for (const skill of this.promptRows(row.id)) {
        if (skill.source_path && !owners.has(skill.source_path)) owners.set(skill.source_path, label);
      }
    }
    return owners;
  }

  // Parts another plugin from the same source holds are not installed again:
  // the inspection says so, and they leave the install list.
  private withoutInstalled(summary: PackageSummary, source: PluginSource, marketplacePlugin: string | null, selfId?: string): PackageSummary {
    const owners = this.installedPaths(source, marketplacePlugin, selfId);
    const held = owners.size === 0 ? [] : summary.install.filter((item) => owners.has(item.path));
    if (held.length === 0) return summary;
    const byPlugin = new Map<string, string[]>();
    for (const item of held) byPlugin.set(owners.get(item.path)!, [...(byPlugin.get(owners.get(item.path)!) ?? []), item.name]);
    return {
      ...summary,
      install: summary.install.filter((item) => !owners.has(item.path)),
      skipped: [...summary.skipped, ...held.map((item) => ({ kind: item.kind, name: item.name, detail: item.path, reason: ALREADY_INSTALLED }))],
      warnings: [
        ...summary.warnings,
        ...[...byPlugin].map(([plugin, names]) => `Bu skill'ler '${plugin}' ile zaten kurulu: ${names.join(', ')}. Yeniden kurulmayacak.`),
      ],
    };
  }

  // The list entry an installed plugin came from, for its update check: the
  // selection stays, and so do the entry's own extras (read from the
  // inventory), so only the package decides what changed.
  private listedOf(row: PluginRow): StageListed | undefined {
    if (row.marketplace_plugin === null) return undefined;
    let selection: string[] | null = null;
    try {
      const parsed: unknown = JSON.parse(row.selection ?? 'null');
      if (Array.isArray(parsed) && parsed.every((path) => typeof path === 'string')) selection = parsed;
      else if (parsed !== null) throw new Error('bad');
    } catch {
      throw new BadRequestException(OLD_FORMAT);
    }
    const extras = (this.parseInventory(row)?.skipped ?? [])
      .filter((item) => item.detail.startsWith(LISTED_MARK) && ['hook', 'mcp', 'agent', 'lsp'].includes(item.kind))
      .map((item) => ({ kind: item.kind as ListedExtra['kind'], detail: item.detail, reason: item.reason }));
    return {
      plugin: row.marketplace_plugin,
      name: row.name,
      description: row.description,
      version: row.version,
      selection,
      extras,
    };
  }

  private getMarketplace(id: string): PluginMarketplaceRow {
    const row = this.db.select().from(pluginMarketplaces).where(eq(pluginMarketplaces.id, id)).get();
    if (!row) throw new NotFoundException('Liste bulunamadı.');
    return row;
  }

  private entriesOf(row: PluginMarketplaceRow): { items: ListedPlugin[]; omitted: number; invalid: number } {
    try {
      const parsed = JSON.parse(row.entries) as { items?: unknown; omitted?: unknown; invalid?: unknown };
      const items = Array.isArray(parsed.items)
        ? parsed.items.filter((item): item is ListedPlugin => !!item && typeof item === 'object' && typeof (item as ListedPlugin).name === 'string')
        : [];
      return { items, omitted: Number(parsed.omitted) || 0, invalid: Number(parsed.invalid) || 0 };
    } catch {
      return { items: [], omitted: 0, invalid: 0 };
    }
  }

  // H8.2-5b: the plugin that already holds all of a list entry, or null. Same
  // url, ref and subfolder only (another ref is another content). With a
  // selection every chosen path must be held by ONE plugin; with none (the
  // package's own discovery) only an install of the whole repository at that
  // source counts. Anything unclear stays installable (null).
  private coveredBy(item: ListedPlugin, url: string, subdir: string | null, ref: string | null): string | null {
    const same = this.db
      .select()
      .from(plugins)
      .where(eq(plugins.source_url, url))
      .all()
      .filter((row) => row.source_subdir === subdir && (row.source_ref ?? null) === ref);
    const chosen = item.selection;
    if (chosen === null || chosen === undefined) {
      return same.find((row) => row.marketplace_plugin === null || row.selection === null)?.name ?? null;
    }
    if (!Array.isArray(chosen) || chosen.length === 0) return null;
    for (const row of same) {
      const held = this.promptRows(row.id).flatMap((skill) => (skill.source_path ? [skill.source_path] : []));
      if (chosen.every((path) => held.some((have) => selects([path], have)))) return row.name;
    }
    return null;
  }

  private marketplaceView(row: PluginMarketplaceRow): MarketplaceView {
    const data = this.entriesOf(row);
    const installed = this.db.select().from(plugins).all().filter((plugin) => plugin.marketplace_plugin !== null);
    return {
      id: row.id,
      name: row.name,
      source: row.source_subdir ? `${row.source_url} (${row.source_subdir})` : row.source_url,
      source_url: row.source_url,
      source_ref: row.source_ref,
      source_subdir: row.source_subdir,
      commit: row.commit_sha?.slice(0, 7) ?? null,
      plugin_count: data.items.length,
      omitted: data.omitted,
      invalid: data.invalid,
      created_at: row.created_at,
      refreshed_at: row.refreshed_at,
      plugins: data.items.map((item) => {
        const base = {
          name: item.name,
          description: typeof item.description === 'string' ? item.description : '',
          version: typeof item.version === 'string' ? item.version : null,
          ...(typeof item.category === 'string' ? { category: item.category } : {}),
          extras: Array.isArray(item.extras) ? item.extras : [],
        };
        if (!item.supported || !item.source) return { ...base, status: 'desteklenmiyor' as const, reason: item.reason ?? 'Desteklenmiyor.' };
        let source: PluginSource;
        try {
          source = parsePluginSource(item.source);
        } catch {
          return { ...base, status: 'desteklenmiyor' as const, reason: 'Kayıtlı kaynak geçersiz; listeyi yenile.' };
        }
        const url = source.kind === 'git' ? source.url : source.path;
        const subdir = source.kind === 'git' ? source.subdir : null;
        const ref = source.kind === 'git' ? source.ref : null;
        const have = installed.find(
          (plugin) =>
            plugin.marketplace_plugin === item.name &&
            plugin.source_url === url &&
            plugin.source_subdir === subdir &&
            (plugin.source_ref ?? null) === ref,
        );
        if (have) return { ...base, status: 'kurulu' as const, installed_plugin_id: have.id };
        const cover = this.coveredBy(item, url, subdir, ref);
        return cover ? { ...base, status: 'kurulu' as const, covered_by: cover } : { ...base, status: 'kurulabilir' as const };
      }),
    };
  }

  listMarketplaces(): MarketplaceView[] {
    return this.db.select().from(pluginMarketplaces).orderBy(sql`rowid`).all().map((row) => this.marketplaceView(row));
  }

  // Fetches the list file the way an inspection fetches a package (same git
  // isolation, time and size limits, no links followed), keeps only that one
  // file's text and removes the working directory.
  private async fetchList(source: PluginSource): Promise<{ parsed: ParsedMarketplace; commit: string | null }> {
    if (source.kind === 'folder') {
      const protectedDirs = [this.options.dir, ...(this.options.dataDir ? [this.options.dataDir] : [])];
      await assertFolderAllowed(source.path, this.options.home ?? homedir(), protectedDirs);
    }
    await mkdir(this.stagingDir, { recursive: true, mode: 0o700 });
    const work = await mkdtemp(join(this.stagingDir, 'l-'));
    const notAList = () => new BadRequestException('Bu adreste .claude-plugin/marketplace.json yok; bu bir eklenti listesi değil.');
    try {
      let commit: string | null = null;
      let base: string;
      if (source.kind === 'git') {
        base = join(work, 'checkout');
        commit = await cloneRepo(source, base, this.git, this.options.sizePollMs);
      } else {
        base = source.path;
      }
      const folder = await resolvePackageRoot(base, [source.kind === 'git' ? source.subdir : null, '.claude-plugin'].filter(Boolean).join('/')).catch(() => {
        throw notAList();
      });
      const file = join(folder, 'marketplace.json');
      const info = await lstat(file).catch(() => null);
      if (!info?.isFile()) throw notAList();
      if (info.size > MAX_LIST_BYTES) throw new BadRequestException('Liste dosyası 1 MiB\'tan büyük olamaz.');
      const read = await readRegularFile(file, MAX_LIST_BYTES).catch(() => null);
      if (!read) throw notAList();
      return { parsed: parseMarketplace(read.data.toString('utf8'), source), commit };
    } catch (error) {
      if (error instanceof BadRequestException) throw error;
      throw new BadRequestException('Liste okunamadı.');
    } finally {
      await rm(work, { recursive: true, force: true });
    }
  }

  private listName(parsed: ParsedMarketplace, source: PluginSource): string {
    const fallback =
      source.kind === 'git'
        ? (source.subdir ?? new URL(source.url).pathname).split('/').filter(Boolean).pop()?.replace(/\.git$/, '')
        : basename(source.path);
    return parsed.name || fallback || 'liste';
  }

  async addMarketplace(input: unknown, request: { fromThisComputer?: boolean } = {}): Promise<MarketplaceView> {
    const source = parsePluginSource(input);
    if (source.kind === 'folder') assertLocalRequest(request.fromThisComputer === true);
    const url = source.kind === 'git' ? source.url : source.path;
    const ref = source.kind === 'git' ? source.ref : null;
    const subdir = source.kind === 'git' ? source.subdir : null;
    const rows = this.db.select().from(pluginMarketplaces).all();
    if (rows.some((row) => row.source_url === url && row.source_ref === ref && row.source_subdir === subdir)) {
      throw new ConflictException('Bu liste zaten ekli.');
    }
    if (rows.length >= MAX_MARKETPLACES) throw new BadRequestException(`En çok ${MAX_MARKETPLACES} liste eklenebilir.`);
    if (this.inspecting) throw new ConflictException('Başka bir inceleme sürüyor.');
    this.inspecting = true;
    try {
      const { parsed, commit } = await this.fetchList(source);
      const now = new Date(this.now());
      const id = `${slugify(this.listName(parsed, source))}-${randomBytes(3).toString('hex')}`;
      this.db
        .insert(pluginMarketplaces)
        .values({
          id,
          name: this.listName(parsed, source),
          source_url: url,
          source_ref: ref,
          source_subdir: subdir,
          commit_sha: commit,
          entries: JSON.stringify({ items: parsed.items, omitted: parsed.omitted, invalid: parsed.invalid }),
          created_at: now,
          refreshed_at: now,
        })
        .run();
      return this.marketplaceView(this.getMarketplace(id));
    } finally {
      this.inspecting = false;
    }
  }

  // Fetches the same list again. A failure leaves the old snapshot as it was.
  async refreshMarketplace(id: string, request: { fromThisComputer?: boolean } = {}): Promise<MarketplaceView> {
    const row = this.getMarketplace(id);
    const source = this.sourceOf(row);
    if (source.kind === 'folder') assertLocalRequest(request.fromThisComputer === true);
    if (this.inspecting) throw new ConflictException('Başka bir inceleme sürüyor.');
    this.inspecting = true;
    try {
      const { parsed, commit } = await this.fetchList(source);
      this.db
        .update(pluginMarketplaces)
        .set({
          name: this.listName(parsed, source),
          commit_sha: commit,
          entries: JSON.stringify({ items: parsed.items, omitted: parsed.omitted, invalid: parsed.invalid }),
          refreshed_at: new Date(this.now()),
        })
        .where(eq(pluginMarketplaces.id, id))
        .run();
      return this.marketplaceView(this.getMarketplace(id));
    } finally {
      this.inspecting = false;
    }
  }

  // Plugins installed from the list stay, and can still be checked for updates.
  async removeMarketplace(id: string): Promise<{ status: 'deleted' }> {
    this.getMarketplace(id);
    this.db.delete(pluginMarketplaces).where(eq(pluginMarketplaces.id, id)).run();
    return { status: 'deleted' };
  }

  // --- H8.2-3: update ---

  // The inventory as install wrote it; null when it cannot be trusted.
  private parseInventory(row: PluginRow): Inventory | null {
    try {
      const parsed = JSON.parse(row.inventory) as Partial<PackageSummary> | null;
      if (!parsed || typeof parsed !== 'object' || !Array.isArray(parsed.install)) return null;
      const sound = parsed.install.every(
        (item) =>
          !!item &&
          typeof item === 'object' &&
          typeof item.path === 'string' &&
          typeof item.name === 'string' &&
          typeof item.description === 'string',
      );
      if (!sound) return null;
      return {
        install: parsed.install,
        skipped: Array.isArray(parsed.skipped) ? parsed.skipped : [],
        warnings: Array.isArray(parsed.warnings) ? parsed.warnings : [],
      };
    } catch {
      return null;
    }
  }

  private promptRows(pluginId: string): SkillRow[] {
    return this.db
      .select()
      .from(skills)
      .where(eq(skills.plugin_id, pluginId))
      .orderBy(sql`rowid`)
      .all()
      .filter((skill) => skill.type === 'prompt');
  }

  // Every prompt row of a plugin must know its file in the package. Rows
  // installed before H8.2-3 do not; they are matched to the inventory in
  // install order and by name, and only when that is unambiguous. Nothing is
  // written unless the stored package reads back as installed and scanning it
  // again gives exactly the paths and names the inventory lists.
  private async ensureSkillPaths(row: PluginRow): Promise<void> {
    const rows = this.promptRows(row.id);
    const pending = rows.filter((skill) => !skill.source_path);
    if (pending.length === 0) return;
    const inventory = this.parseInventory(row);
    if (!inventory) throw new BadRequestException(OLD_FORMAT);
    const files = await this.storedPackage(row).catch(() => null);
    if (!files) throw new BadRequestException(OLD_FORMAT);
    let scanned: InstallItem[];
    try {
      scanned = scanPackage(files, [], row.name).install;
    } catch {
      throw new BadRequestException(OLD_FORMAT);
    }
    const listed = (items: InstallItem[]) => JSON.stringify(items.map((item) => [item.path, item.name]));
    if (listed(scanned) !== listed(inventory.install)) throw new BadRequestException(OLD_FORMAT);
    const taken = new Set(rows.map((skill) => skill.source_path).filter(Boolean));
    const items = inventory.install.filter((item) => !taken.has(item.path));
    const fits = (skill: SkillRow, item: InstallItem) =>
      skill.name === item.name || skill.name.startsWith(`${row.name}:${item.name}`);
    const match = new Map<string, string>();
    if (pending.length === items.length && pending.every((skill, at) => fits(skill, items[at]))) {
      pending.forEach((skill, at) => match.set(skill.id, items[at].path));
    } else {
      for (const skill of pending) {
        const own = items.filter((item) => fits(skill, item));
        const rivals = pending.filter((other) => own.length === 1 && fits(other, own[0]));
        if (own.length === 1 && rivals.length === 1) match.set(skill.id, own[0].path);
      }
    }
    if (pending.some((skill) => !match.has(skill.id))) throw new BadRequestException(OLD_FORMAT);
    this.db.transaction((tx) => {
      for (const [id, path] of match) tx.update(skills).set({ source_path: path }).where(eq(skills.id, id)).run();
    });
  }

  // The stored source goes through the same parsing and checks as an install
  // did: a value the database holds is not trusted to still be one.
  private sourceOf(row: { source_url: string; source_ref: string | null; source_subdir: string | null }): PluginSource {
    const git = /^https:\/\//i.test(row.source_url);
    const fragment = row.source_ref || row.source_subdir ? `#${row.source_ref ?? ''}${row.source_subdir ? `:${row.source_subdir}` : ''}` : '';
    let source: PluginSource;
    try {
      source = parsePluginSource(git ? `${row.source_url}${fragment}` : row.source_url);
    } catch {
      throw new BadRequestException(BAD_SOURCE);
    }
    const same =
      source.kind === 'git'
        ? git && source.url === row.source_url && source.ref === row.source_ref && source.subdir === row.source_subdir
        : !git && source.path === row.source_url && !row.source_ref && !row.source_subdir;
    if (!same) throw new BadRequestException(BAD_SOURCE);
    return source;
  }

  // What the installed plugin looks like right now: every part that belongs
  // to it, its switches, its connections' shape and who holds what. A check
  // keeps this; an update applies only while it is unchanged.
  private stateSignature(row: PluginRow): string {
    const hash = (value: string | null) => createHash('sha256').update(value ?? '').digest('hex');
    const own = this.skillsOf(row.id).sort((a, b) => (a.id < b.id ? -1 : 1));
    const links = own.length
      ? this.db
          .select()
          .from(agentSkills)
          .where(inArray(agentSkills.skill_id, own.map((skill) => skill.id)))
          .all()
          .map((link) => `${link.agent_id}\u0000${link.skill_id}`)
          .sort()
      : [];
    return hash(
      JSON.stringify([
        row.name,
        row.active,
        row.content_digest,
        row.commit_sha,
        // The plugin row itself: where it comes from and what it says it is.
        row.source_url,
        row.source_ref,
        row.source_subdir,
        row.trust,
        row.version,
        row.description,
        hash(row.inventory),
        own.map((s) => [s.id, s.type, s.name, s.source_path, s.description, hash(s.content), s.active, s.needs_reapproval, s.cleanup_failed, hash(s.connection)]),
        links,
      ]),
    );
  }

  // The same inspection as an install, of the same source. Nothing is
  // installed; the fresh copy waits under an update id.
  async checkUpdate(id: string, request: { fromThisComputer?: boolean } = {}): Promise<UpdateCheck> {
    const row = this.getRow(id);
    const source = this.sourceOf(row);
    const from = { commit: row.commit_sha?.slice(0, 7) ?? null, version: row.version };
    const empty = {
      from,
      trust_from: row.trust as TrustLevel,
      changed: [],
      added: [],
      removed: [],
      connections: [],
      skipped_changes: [],
      warnings: [],
      not_fully_shown_count: 0,
    };
    if (source.kind === 'git' && source.ref && FULL_SHA.test(source.ref)) {
      return {
        ...empty,
        status: 'sabit',
        message: 'Bu eklenti sabit bir sürüme kurulu; güncellemek için kaldırıp yeni sürümü kur.',
      };
    }
    if (source.kind === 'folder') assertLocalRequest(request.fromThisComputer === true);
    const oldFiles = await this.storedPackage(row);
    await this.ensureSkillPaths(row);
    if (this.inspecting) throw new ConflictException('Başka bir inceleme sürüyor.');
    this.inspecting = true;
    let staged: Inspection;
    try {
      // A second check replaces the first one for the same plugin.
      for (const [other, held] of [...this.inspections]) if (held.forPlugin === id) await this.discard(other);
      staged = await this.stage(source, { id, digest: row.content_digest }, this.listedOf(row));
    } finally {
      this.inspecting = false;
    }
    const updateId = staged.result.inspection_id;
    try {
      const fresh = await readPackage(join(this.stagingDir, updateId, 'tree'));
      // From here to the end there is no await: the plan, the state it was
      // made from and its signature belong to one moment.
      const current = this.getRow(id);
      if (current.content_digest !== row.content_digest) throw new ConflictException(CHANGED_SINCE_CHECK);
      const plan = this.plan(current, oldFiles, fresh.files, staged.result, staged.digest === row.content_digest);
      const view = planView(plan);
      // The same content is "current" unless an update that died left parts
      // behind: those show up as removals and this check finishes the job.
      if (staged.digest === row.content_digest && view.removed.length === 0 && view.connections.length === 0) {
        await this.discard(updateId);
        return { ...empty, status: 'guncel', message: 'Güncel.' };
      }
      staged.stateSig = this.stateSignature(current);
      staged.planSig = fingerprint(view);
      const next = staged.result;
      return {
        status: 'degisti',
        update_id: updateId,
        from,
        to: { commit: next.commit?.slice(0, 7) ?? null, version: next.version },
        trust_from: row.trust as TrustLevel,
        trust_to: next.trust,
        ...view,
      };
    } catch (error) {
      await this.discard(updateId);
      throw error;
    }
  }

  // Whether a secret may follow this connection to its new definition: only
  // when it goes to the same target.
  private keepsSecrets(skill: SkillRow | undefined, analysis: Analysis): boolean {
    if (!skill || !analysis.build) return false;
    let old: unknown = null;
    try {
      old = JSON.parse(skill.connection ?? 'null');
    } catch {
      old = null;
    }
    return sameTarget(old, analysis.build({}));
  }

  // What would change, from the installed state and the fresh copy alone.
  // sameContent: the fresh copy is byte for byte the installed package; only
  // what an update that died left behind can then be in the plan (removals).
  private plan(
    row: PluginRow,
    oldFiles: PackageFile[],
    newFiles: PackageFile[],
    next: PackageSummary,
    sameContent = false,
  ): UpdatePlan {
    // Rows must already know their package file (the check fills them in).
    if (this.promptRows(row.id).some((skill) => !skill.source_path)) throw new BadRequestException(OLD_FORMAT);
    const before = this.parseInventory(row);
    if (!before) throw new BadRequestException(OLD_FORMAT);
    const text = (files: PackageFile[]) => new Map(files.map((f) => [f.path, f.data.toString('utf8')]));
    const oldText = text(oldFiles);
    const newText = text(newFiles);
    const rowOf = new Map(this.promptRows(row.id).map((skill) => [skill.source_path, skill]));
    const oldItems = new Map(before.install.map((item) => [item.path, item]));
    const newPaths = new Set(next.install.map((item) => item.path));

    const changed: UpdatePlan['changed'] = [];
    const added: UpdatePlan['added'] = [];
    const taken = new Set(this.db.select({ name: skills.name }).from(skills).all().map((r) => nameToken(r.name)));
    for (const item of sameContent ? [] : next.install) {
      const old = oldItems.get(item.path);
      if (!old) {
        const name = claimName(taken, row.name, item.name);
        const content = installedContent(newText.get(item.path)!, name, item.description);
        added.push({ item, name, content, body: bodyView(content) });
        continue;
      }
      const skill = rowOf.get(item.path);
      if (!skill) continue; // the user deleted this one; an update does not bring it back
      const was = installedContent(oldText.get(item.path) ?? '', skill.name, old.description);
      const content = installedContent(newText.get(item.path)!, skill.name, item.description);
      // Both sides go through the same wrapper before they are compared, so a
      // difference in how the front matter is quoted is not a change. Saving
      // a skill again rewraps its text the same way.
      const canon = (description: string, value: string) => authoredSkillContent(skill.name, description, value);
      const shownOld = canon(old.description, was);
      const shownNew = canon(item.description, content);
      if (shownOld === shownNew) continue;
      changed.push({
        skill,
        kind: item.kind,
        description: item.description,
        content,
        diff: lineDiff(shownOld, shownNew),
        edited_locally: skill.description !== old.description || canon(old.description, skill.content ?? '') !== shownOld,
      });
    }
    // Every prompt row whose file the fresh package no longer has. That is
    // what a new version dropped, and also what an update that died after its
    // switch left behind (its path is in neither inventory).
    const removed = this.promptRows(row.id).flatMap((skill) => {
      const path = skill.source_path!;
      if (newPaths.has(path)) return [];
      const assigned_to = this.db
        .select({ name: agents.name })
        .from(agentSkills)
        .innerJoin(agents, eq(agentSkills.agent_id, agents.id))
        .where(eq(agentSkills.skill_id, skill.id))
        .all()
        .map((agent) => agent.name);
      return [{ skill, kind: oldItems.get(path)?.kind ?? (path.startsWith('commands/') ? 'command' : 'skill'), assigned_to }];
    });

    const oldDefs = new Map(readServerDefs(oldFiles).map((def) => [def.server, def]));
    const newDefs = new Map(readServerDefs(newFiles).map((def) => [def.server, def]));
    const have = this.addedServers(row.id);
    const own = new Map(this.skillsOf(row.id).map((skill) => [skill.id, skill]));
    const connections: UpdatePlan['connections'] = [];
    for (const [server, def] of newDefs) {
      const analysis = analyzeServer(def, newFiles);
      const now = analysis.description;
      const oldDef = oldDefs.get(server);
      if (!oldDef) {
        connections.push({ server, change: 'yeni', new: connectionShape(now), has_connection: false });
        continue;
      }
      const was = analyzeServer(oldDef, oldFiles).description;
      if (connectionSignature(was) === connectionSignature(now)) continue;
      const skillId = have.get(server);
      connections.push({
        server,
        change: 'degisti',
        old: connectionShape(was),
        new: connectionShape(now),
        has_connection: have.has(server),
        ...(skillId ? { keeps_secrets: this.keepsSecrets(own.get(skillId), analysis) } : {}),
        skillId,
      });
    }
    for (const [server, def] of oldDefs) {
      if (newDefs.has(server)) continue;
      connections.push({
        server,
        change: 'kaldirildi',
        old: connectionShape(analyzeServer(def, oldFiles).description),
        has_connection: have.has(server),
        skillId: have.get(server),
      });
    }
    // A connection of a server neither version has: left by an update that died.
    for (const [server, skillId] of have) {
      if (oldDefs.has(server) || newDefs.has(server)) continue;
      connections.push({ server, change: 'kaldirildi', has_connection: true, skillId });
    }

    // Servers have their own section.
    const key = (item: PackageSummary['skipped'][number]) => `${item.kind}\u0000${item.name}\u0000${item.detail}`;
    // Parts left out on purpose (not in the list entry, held by another plugin) are not changes.
    const reported = (i: PackageSummary['skipped'][number]) => i.kind !== 'mcp' && i.reason !== NOT_PART && i.reason !== ALREADY_INSTALLED;
    const oldSkipped = new Map(before.skipped.filter(reported).map((i) => [key(i), i]));
    const newSkipped = new Map(next.skipped.filter(reported).map((i) => [key(i), i]));
    const skipped_changes = [
      ...[...newSkipped].filter(([k]) => !oldSkipped.has(k)).map(([, i]) => ({ change: 'yeni' as const, ...i })),
      ...[...oldSkipped].filter(([k]) => !newSkipped.has(k)).map(([, i]) => ({ change: 'kaldirildi' as const, ...i })),
    ];
    const knownWarnings = new Set(before.warnings);
    return {
      changed,
      added,
      removed,
      connections,
      skipped_changes,
      warnings: next.warnings.filter((warning) => !knownWarnings.has(warning)),
    };
  }

  // Applies exactly the copy the check staged, to exactly the state the check
  // looked at. The new version's folder lands beside the old one first, the
  // database switches in one transaction, and the old folder goes last:
  // whichever step a crash interrupts, the database names the version to keep
  // and start-up removes the other.
  async update(id: string, updateId: unknown) {
    const staged = typeof updateId === 'string' ? this.inspections.get(updateId) : undefined;
    if (!staged || staged.forPlugin !== id) throw new NotFoundException(UPDATE_GONE);
    const key = staged.result.inspection_id;
    if (this.now() > staged.expiresAt) {
      await this.discard(key);
      throw new NotFoundException(UPDATE_GONE);
    }
    // Claimed before the first await: one check updates at most once, and a
    // plugin is never updated twice at the same time.
    if (this.updating.has(id)) throw new ConflictException('Bu eklenti şu anda güncelleniyor.');
    this.updating.add(id);
    clearTimeout(staged.timer);
    this.inspections.delete(key);
    const work = join(this.stagingDir, key);
    try {
      return await this.applyUpdate(this.getRow(id), staged, join(work, 'tree'));
    } finally {
      this.updating.delete(id);
      await rm(work, { recursive: true, force: true });
    }
  }

  private async applyUpdate(row: PluginRow, staged: Inspection, tree: string) {
    const { result, digest } = staged;
    const changedError = () => new BadRequestException('Paket denetimden sonra değişmiş; yeniden denetle.');
    const movedOn = () => new ConflictException(CHANGED_SINCE_CHECK);
    if (row.content_digest !== staged.baseDigest || this.stateSignature(row) !== staged.stateSig) throw movedOn();
    const fresh = await readPackage(tree).catch(() => {
      throw changedError();
    });
    if (fresh.links.length > 0 || packageDigest(fresh.files) !== digest) throw changedError();
    if (result.install.length === 0) {
      throw new BadRequestException('Yeni sürümde kurulacak skill ya da komut yok; eklentiyi kaldır.');
    }
    const oldFiles = await this.storedPackage(row);
    // The plan and the state are read again with no await between them, and
    // the plan must be the very one the user was shown.
    const current = this.getRow(row.id);
    if (this.stateSignature(current) !== staged.stateSig) throw movedOn();
    // Same content: finishing what an update that died left. The installed
    // folder and the plugin row stay exactly as they are.
    const sameContent = digest === row.content_digest;
    const plan = this.plan(current, oldFiles, fresh.files, result, sameContent);
    if (fingerprint(planView(plan)) !== staged.planSig) throw movedOn();

    const oldKey = row.commit_sha ?? row.content_digest;
    const newKey = result.commit ?? digest;
    if (!sameContent && newKey === oldKey) throw changedError();
    const home = join(this.options.dir, row.id);
    const stored = join(home, newKey);
    if (!sameContent) {
      // Only ever the leftover of an attempt that failed: never the installed one.
      await removeTree(stored);
      await rename(tree, stored);
    }

    const addedIds: string[] = [];
    try {
      this.db.transaction((tx) => {
        // Nothing may have moved since the plan was made.
        const latest = tx.select().from(plugins).where(eq(plugins.id, row.id)).get();
        if (!latest || this.stateSignature(latest) !== staged.stateSig) throw movedOn();
        const now = new Date(this.now());
        const { inspection_id: _, ...inventory } = result;
        if (!sameContent) {
          tx.update(plugins)
            .set({
              description: result.description,
              version: result.version,
              commit_sha: result.commit,
              content_digest: digest,
              inventory: JSON.stringify(inventory),
              trust: result.trust,
            })
            .where(eq(plugins.id, row.id))
            .run();
        }
        // Identity, assignments and the on / off switch stay as they are.
        for (const c of plan.changed) {
          tx.update(skills)
            .set({ content: c.content, description: c.description, gateway_synced: false, updated_at: now })
            .where(eq(skills.id, c.skill.id))
            .run();
        }
        for (const { item, name, content } of plan.added) {
          const skillId = `${slugify(name)}-${randomBytes(3).toString('hex')}`;
          tx.insert(skills)
            .values({
              id: skillId,
              name,
              description: item.description,
              type: 'prompt',
              source: 'authored',
              tags: '[]',
              content,
              plugin_id: row.id,
              source_path: item.path,
              active: row.active,
              created_at: now,
              updated_at: now,
            })
            .run();
          addedIds.push(skillId);
        }
        // A connection whose definition moved is switched off, as it was.
        for (const c of plan.connections) {
          if (c.change === 'degisti' && c.skillId) {
            tx.update(skills)
              .set({ active: false, needs_reapproval: true, gateway_synced: false, updated_at: now })
              .where(eq(skills.id, c.skillId))
              .run();
          }
        }
      });
    } catch (error) {
      // The refusal is what the caller gets, even when the new folder cannot
      // be removed now: start-up drops it later (the database names the
      // installed version).
      if (!sameContent) {
        await removeTree(stored).catch((failure) =>
          this.logger.warn(`Eklenti ${row.id}: yeni sürüm klasörü silinemedi (${describe(failure)}); açılışta temizlenecek.`),
        );
      }
      throw error;
    }
    if (!sameContent) {
      await setWritable(stored, false);
      await removeTree(join(home, oldKey));
    }

    let unsynced = 0;
    let cleanupFailed = 0;
    for (const c of plan.changed) if (!(await this.skillsService.republish(c.skill.id)).gateway_synced) unsynced++;
    for (const skillId of addedIds) if (!(await this.skillsService.publish(skillId)).gateway_synced) unsynced++;
    const reapproval = plan.connections.filter((c) => c.change === 'degisti' && c.skillId);
    for (const c of reapproval) {
      if (!(await this.skillsService.republish(c.skillId!, { syncAgents: true })).gateway_synced) unsynced++;
    }
    const gone = plan.connections.filter((c) => c.change === 'kaldirildi' && c.skillId);
    for (const skillId of [...plan.removed.map((r) => r.skill.id), ...gone.map((c) => c.skillId!)]) {
      if (!(await this.skillsService.removeWithCleanup(skillId))) cleanupFailed++;
    }
    return {
      plugin: this.view(this.getRow(row.id)),
      skills_updated: plan.changed.length,
      skills_added: plan.added.length,
      skills_removed: plan.removed.length,
      connections_removed: gone.length,
      connections_reapproval: reapproval.length,
      unsynced,
      cleanup_failed: cleanupFailed,
    };
  }

  // The stored package, and an inventory that reads as install wrote it. Only
  // with both may an old version folder be removed.
  private async verified(row: PluginRow) {
    const inventory = this.parseInventory(row);
    if (!inventory) return null;
    const files = await this.storedPackage(row).catch(() => null);
    return files ? { inventory, files } : null;
  }

  // Approves the new definition of a connection an update switched off.
  async reapprove(id: string, server: string, body: { values?: unknown }, request: { fromThisComputer?: boolean } = {}) {
    const row = this.getRow(id);
    if (!row.active) throw new BadRequestException('Eklenti devre dışı; önce etkinleştir.');
    const files = await this.storedPackage(row);
    const skillId = this.addedServers(id).get(server);
    const skill = skillId ? this.skillsOf(id).find((s) => s.id === skillId) : undefined;
    if (!skill?.needs_reapproval) throw new BadRequestException('Bu bağlantı yeniden onay beklemiyor.');
    const def = readServerDefs(files).find((d) => d.server === server);
    if (!def) throw new BadRequestException('Bilinmeyen sunucu.');
    const analysis = analyzeServer(def, files);
    const { description } = analysis;
    if (!description.supported || !analysis.build) {
      throw new BadRequestException(`Bu sunucu eklenemez: ${description.reason ?? 'desteklenmiyor'}.`);
    }
    if (description.transport === 'stdio' && request.fromThisComputer !== true) {
      throw new BadRequestException('Komut çalıştıran bağlantı yalnız bu bilgisayardaki uygulamadan onaylanabilir.');
    }
    const values = this.readValues(description, body?.values);
    // A secret under the same name keeps its stored value unless a new one is
    // sent, and only while the connection still goes to the same target.
    // Otherwise the old value is not carried over (its file goes with the
    // replacement) and the field counts as empty.
    let old: { env?: Record<string, unknown>; bearer_token_env?: unknown } = {};
    try {
      old = JSON.parse(skill.connection ?? '{}');
    } catch {
      old = {};
    }
    const kept: Record<string, string> = {};
    if (this.keepsSecrets(skill, analysis)) {
      for (const field of description.fields) {
        if (!field.secret || (values[field.name] ?? '') !== '') continue;
        const stored = description.transport === 'http' ? old.bearer_token_env : old.env?.[field.name];
        if (typeof stored === 'string' && stored.startsWith('$SECRET:')) kept[field.name] = stored;
      }
    }
    const connection = analysis.build({ ...values, ...kept });
    return this.skillsService.replaceApprovedConnection(skill.id, connection);
  }

  async removeConnection(id: string, server: string): Promise<{ status: 'deleted' | 'cleanup_failed' }> {
    this.getRow(id);
    const skillId = this.addedServers(id).get(server);
    if (!skillId) throw new NotFoundException('Bağlantı bulunamadı.');
    return { status: (await this.skillsService.removeWithCleanup(skillId)) ? 'deleted' : 'cleanup_failed' };
  }

  private readValues(description: ConnectionDescription, sent: unknown = {}): Record<string, string> {
    return readConnectionValues(description, sent);
  }

  private getRow(id: string): PluginRow {
    const row = this.db.select().from(plugins).where(eq(plugins.id, id)).get();
    if (!row) throw new NotFoundException(`Eklenti bulunamadı: ${id}`);
    return row;
  }

  private skillsOf(pluginId: string) {
    return this.db.select().from(skills).where(eq(skills.plugin_id, pluginId)).all();
  }

  private view(row: PluginRow, unfinished = false): PluginView {
    const own = this.skillsOf(row.id);
    let total = 0;
    try {
      total = (JSON.parse(row.inventory) as { skipped?: { kind?: string }[] }).skipped?.filter((s) => s.kind === 'mcp').length ?? 0;
    } catch {
      total = 0;
    }
    return {
      id: row.id,
      name: row.name,
      description: row.description,
      version: row.version,
      source: row.source_subdir ? `${row.source_url} (${row.source_subdir})` : row.source_url,
      source_url: row.source_url,
      source_ref: row.source_ref,
      source_subdir: row.source_subdir,
      commit: row.commit_sha?.slice(0, 7) ?? null,
      marketplace_plugin: row.marketplace_plugin,
      trust: row.trust as TrustLevel,
      skill_count: own.filter((skill) => skill.type === 'prompt').length,
      connections: { total, added: own.filter((skill) => skill.type === 'mcp').length },
      active: row.active,
      cleanup_failed: own.some((skill) => skill.cleanup_failed),
      unfinished_update: unfinished,
      created_at: row.created_at,
    };
  }
}
