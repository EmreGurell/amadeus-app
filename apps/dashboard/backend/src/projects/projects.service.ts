import {
  BadRequestException,
  Inject,
  Injectable,
  NotFoundException,
  UnauthorizedException,
} from '@nestjs/common';
import { eq } from 'drizzle-orm';
import { exportRecipe, validateRecipe } from './project-recipe';
import { EventsService } from '../events/events.service';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import type { RequestIdentity } from '../devices/auth-identity';
import { EnvironmentsService } from '../environments/environments.service';
import { TokenStoreService } from '../github-auth/token-store.service';
import { chatProjects, projects, type ProjectRow } from '../db/schema';

export interface CreateProjectInput {
  name: string;
  repo_path: string;
  vault_note: string;
  // Amadeus#27 6d-1: optional GitHub source - see schema.ts's doc comment
  // on projects.github_url/default_branch for why both are nullable and
  // repo_path keeps its existing meaning regardless.
  github_url?: string;
  default_branch?: string;
}

export type UpdateProjectInput = Partial<CreateProjectInput>;

const REQUIRED_FIELDS: (keyof CreateProjectInput)[] = [
  'name',
  'repo_path',
  'vault_note',
];

// default_branch alone (no github_url) has nothing to name a branch OF -
// same "one implies the other" shape create()'s target_agent_id/loop
// validation already uses elsewhere in this codebase (tasks.service.ts).
const OPTIONAL_GITHUB_FIELDS: (keyof CreateProjectInput)[] = [
  'github_url',
  'default_branch',
];

function assertNonEmptyString(value: unknown, field: string): void {
  if (typeof value !== 'string' || value.trim().length === 0) {
    throw new BadRequestException(`${field} boş olamaz`);
  }
}

function validateGithubFields(input: Partial<CreateProjectInput>): void {
  for (const field of OPTIONAL_GITHUB_FIELDS) {
    if (input[field] !== undefined) assertNonEmptyString(input[field], field);
  }
  if (input.default_branch !== undefined && input.github_url === undefined) {
    throw new BadRequestException(
      'default_branch yalnız github_url ile birlikte verilebilir',
    );
  }
}

// Amadeus#27 6d-2: what a gateway needs to clone a project's GitHub
// source. Mirrors vault-config.service.ts's VaultStatus/selectRepo shape -
// same credential (the vault OAuth token), reused for a different repo.
export interface CloneCredential {
  repo_url: string;
  oauth_token: string;
  default_branch: string | null;
}

@Injectable()
export class ProjectsService {
  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    private readonly environments: EnvironmentsService,
    private readonly tokenStore: TokenStoreService,
    private readonly events: EventsService,
  ) {}

  list(): ProjectRow[] {
    return this.db.select().from(projects).all();
  }

  get(id: number): ProjectRow {
    const row = this.db
      .select()
      .from(projects)
      .where(eq(projects.id, id))
      .get();
    if (!row) throw new NotFoundException(`Proje bulunamadı: ${id}`);
    return row;
  }

  create(input: CreateProjectInput): ProjectRow {
    for (const field of REQUIRED_FIELDS)
      assertNonEmptyString(input[field], field);
    validateGithubFields(input);
    return this.db
      .insert(projects)
      .values({
        name: input.name,
        repo_path: input.repo_path,
        vault_note: input.vault_note,
        github_url: input.github_url ?? null,
        default_branch: input.default_branch ?? null,
      })
      .returning()
      .get();
  }

  update(id: number, input: UpdateProjectInput): ProjectRow {
    const existing = this.get(id); // 404 if missing
    const patch: UpdateProjectInput = {};
    for (const field of [...REQUIRED_FIELDS, ...OPTIONAL_GITHUB_FIELDS]) {
      if (input[field] === undefined) continue;
      assertNonEmptyString(input[field], field);
      patch[field] = input[field];
    }
    if (Object.keys(patch).length === 0) {
      throw new BadRequestException(
        'Güncellenecek en az bir alan gerekli (name, repo_path, vault_note, github_url, default_branch)',
      );
    }
    // default_branch requires a github_url on the EFFECTIVE row (existing +
    // this patch), not just within the patch itself - a caller updating
    // only default_branch on a project that already has a github_url must
    // not be rejected for "not sending github_url again" in the same call.
    const effectiveGithubURL =
      patch.github_url !== undefined ? patch.github_url : existing.github_url;
    if (patch.default_branch !== undefined && !effectiveGithubURL) {
      throw new BadRequestException(
        'default_branch yalnız github_url ile birlikte verilebilir',
      );
    }
    return this.db
      .update(projects)
      .set(patch)
      .where(eq(projects.id, id))
      .returning()
      .get();
  }

  exportRecipe(id: number, includeUrl: boolean, includeInstructions: boolean) {
    const project = this.get(id);
    const chat = this.db.select().from(chatProjects).where(eq(chatProjects.repo_id, id)).get();
    return exportRecipe(project, chat, includeUrl, includeInstructions);
  }

  importRecipe(input: unknown) {
    if (!input || typeof input !== 'object' || Array.isArray(input)) throw new BadRequestException('Geçersiz içe aktarma');
    const body = input as Record<string, unknown>;
    if (Object.keys(body).some((key) => !['recipe', 'repo_path', 'vault_note', 'github_url'].includes(key))) throw new BadRequestException('Geçersiz içe aktarma alanları');
    const recipe = validateRecipe(body.recipe);
    assertNonEmptyString(body.repo_path, 'repo_path');
    assertNonEmptyString(body.vault_note, 'vault_note');
    if (body.github_url !== undefined) assertNonEmptyString(body.github_url, 'github_url');
    const githubUrl = (body.github_url as string | undefined) ?? recipe.github_url;
    const projectInput: CreateProjectInput = {
      name: recipe.name, repo_path: body.repo_path as string, vault_note: body.vault_note as string,
      ...(githubUrl ? { github_url: githubUrl } : {}),
      ...(recipe.default_branch ? { default_branch: recipe.default_branch } : {}),
    };
    validateGithubFields(projectInput);
    const result = this.db.transaction((tx) => {
      const project = tx.insert(projects).values({ ...projectInput, github_url: githubUrl ?? null, default_branch: recipe.default_branch ?? null }).returning().get();
      const now = new Date();
      const chat = tx.insert(chatProjects).values({ name: recipe.chat?.name ?? recipe.name, icon: recipe.chat?.icon ?? 'folder', color: recipe.chat?.color ?? 'gray', instructions: recipe.chat?.instructions ?? '', repo_id: project.id, created_at: now, updated_at: now }).returning().get();
      return { project, chat: { ...chat, repo: { id: project.id, name: project.name, repo_path: project.repo_path, github_url: project.github_url, default_branch: project.default_branch } } };
    });
    this.events.record('chat_projects', String(result.chat.id), 'created');
    return result;
  }

  remove(id: number): void {
    this.get(id); // 404 if missing
    // A chat project linked to this repo stays, without the link
    // (chat_projects.repo_id has no FK, see db/schema.ts).
    this.db.transaction((tx) => {
      tx.update(chatProjects).set({ repo_id: null }).where(eq(chatProjects.repo_id, id)).run();
      tx.delete(projects).where(eq(projects.id, id)).run();
    });
  }

  // Amadeus#27 6d-2: a registered environment (never a person's own
  // session or a paired reviewer phone - see EnvironmentsService's
  // assertMayActAsEnvironment doc comment) that discovers it has no local
  // clone of this project yet calls this to get what it needs to make one.
  // Fails closed at every step: unknown project, no github_url on it (a
  // local-only project has nothing to clone), an identity not entitled to
  // act as environmentId, or GitHub never connected all reject before any
  // credential is returned.
  cloneCredential(
    id: number,
    environmentId: string,
    identity: RequestIdentity,
  ): CloneCredential {
    const project = this.get(id); // 404 if missing
    if (!project.github_url) {
      throw new BadRequestException(
        `Proje #${id} bir GitHub kaynağı belirtmiyor (github_url yok)`,
      );
    }
    this.environments.assertMayActAsEnvironment(environmentId, identity);
    const token = this.tokenStore.read();
    if (!token) {
      throw new UnauthorizedException(
        "GitHub'a bağlı değil - önce cihaz akışını tamamlayın",
      );
    }
    return {
      repo_url: project.github_url,
      oauth_token: token.access_token,
      default_branch: project.default_branch,
    };
  }
}
