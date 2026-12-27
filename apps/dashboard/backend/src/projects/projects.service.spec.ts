import { BadRequestException, ForbiddenException, NotFoundException, UnauthorizedException } from '@nestjs/common';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

// Amadeus#27 6d-2: ProjectsService.cloneCredential reads TokenStoreService,
// which resolves its file under homedir() - same jest.mock trick
// token-store.service.spec.ts already uses (jest.spyOn can't redefine
// node:os's homedir under this Node/Jest combo).
jest.mock('node:os', () => ({
  ...jest.requireActual('node:os'),
  homedir: jest.fn(),
}));

import { homedir } from 'node:os';
import { createDb, type DrizzleDb } from '../db/client';
import type { RequestIdentity } from '../devices/auth-identity';
import { EventsService } from '../events/events.service';
import { EnvironmentsService } from '../environments/environments.service';
import { TokenStoreService } from '../github-auth/token-store.service';
import { ProjectsService } from './projects.service';
import { chatProjects } from '../db/schema';
import { eq } from 'drizzle-orm';

const LEGACY: RequestIdentity = { kind: 'legacy', id: 'legacy', name: 'legacy' };

describe('ProjectsService', () => {
  let db: DrizzleDb;
  let service: ProjectsService;
  let environments: EnvironmentsService;
  let tokenStore: TokenStoreService;
  let events: EventsService;
  let tempHome: string;

  beforeEach(() => {
    tempHome = mkdtempSync(join(tmpdir(), 'amadeus-projects-test-'));
    (homedir as jest.Mock).mockReturnValue(tempHome);
    db = createDb(':memory:'); // fresh, unseeded schema per test
    environments = new EnvironmentsService(db, new EventsService(db));
    tokenStore = new TokenStoreService();
    events = new EventsService(db);
    service = new ProjectsService(db, environments, tokenStore, events);
  });

  afterEach(() => {
    rmSync(tempHome, { recursive: true, force: true });
  });

  it('exports only selected portable fields and imports with local settings', () => {
    const original = service.create({ name: 'Example', repo_path: '/local/private', vault_note: 'Private', github_url: 'https://example.org/team/repo.git', default_branch: 'main' });
    db.insert(chatProjects).values({ name: 'Chat', icon: 'code', color: 'blue', instructions: 'Work carefully', repo_id: original.id, created_at: new Date(), updated_at: new Date() }).run();
    const recipe = service.exportRecipe(original.id, false, false);
    expect(recipe).toEqual({ version: 1, name: 'Example', default_branch: 'main', chat: { name: 'Chat', icon: 'code', color: 'blue' } });
    const full = service.exportRecipe(original.id, true, true);
    expect(full.github_url).toBe('https://example.org/team/repo.git');
    expect(full.chat?.instructions).toBe('Work carefully');
    const record = jest.spyOn(events, 'record');
    const imported = service.importRecipe({ recipe: full, repo_path: '/new/location', vault_note: 'New note' });
    expect(record).toHaveBeenCalledWith('chat_projects', String(imported.chat.id), 'created');
    expect(imported.project.repo_path).toBe('/new/location');
    expect(imported.project.default_branch).toBe('main');
    expect(db.select().from(chatProjects).where(eq(chatProjects.repo_id, imported.project.id)).get()?.instructions).toBe('Work carefully');
  });

  it('rejects unexpected fields and credential-bearing URLs without creating a project', () => {
    expect(() => service.importRecipe({ recipe: { version: 2, name: 'A' }, repo_path: '/repo', vault_note: 'A' })).toThrow(BadRequestException);
    expect(() => service.importRecipe({ recipe: { version: 1, name: 'A', secret: 'value' }, repo_path: '/repo', vault_note: 'A' })).toThrow(BadRequestException);
    expect(() => service.importRecipe({ recipe: { version: 1, name: 'A', chat: { name: 'A', icon: 'folder', color: 'gray', instructions: 'x'.repeat(8001) } }, repo_path: '/repo', vault_note: 'A' })).toThrow(BadRequestException);
    expect(() => service.importRecipe({ recipe: { version: 1, name: 'A', github_url: 'https://user:password@example.org/repo' }, repo_path: '/repo', vault_note: 'A' })).toThrow(BadRequestException);
    expect(() => service.importRecipe({ recipe: { version: 1, name: 'A', default_branch: 'main' }, repo_path: '/repo', vault_note: 'A' })).toThrow(BadRequestException);
    expect(service.list()).toHaveLength(0);
  });

  it('preserves valid slash names and Unicode instructions', () => {
    const original = service.create({ name: 'Frontend / Backend', repo_path: '/repo', vault_note: 'A' });
    const instructions = 'x'.repeat(7999) + '😀';
    db.insert(chatProjects).values({ name: 'Frontend / Backend', icon: 'code', color: 'blue', instructions, repo_id: original.id, created_at: new Date(), updated_at: new Date() }).run();
    const recipe = service.exportRecipe(original.id, false, true);
    expect(recipe.chat?.instructions).toBe(instructions);
    expect(service.importRecipe({ recipe, repo_path: '/new', vault_note: 'A' }).chat.name).toBe('Frontend / Backend');
  });

  it('rolls back the repository if the chat project cannot be created', () => {
    db.$client.exec("CREATE TRIGGER reject_recipe_chat BEFORE INSERT ON chat_projects BEGIN SELECT RAISE(ABORT, 'rejected'); END");
    expect(() => service.importRecipe({ recipe: { version: 1, name: 'A' }, repo_path: '/repo', vault_note: 'A' })).toThrow();
    expect(service.list()).toHaveLength(0);
  });

  it('list() returns an empty array on a fresh database', () => {
    expect(service.list()).toEqual([]);
  });

  it('create() inserts a project and returns it with a generated id', () => {
    const row = service.create({
      name: 'Amadeus',
      repo_path: '~/Documents/amadeus',
      vault_note: 'Projects/Amadeus',
    });

    expect(row.id).toEqual(expect.any(Number));
    expect(row.name).toBe('Amadeus');
    expect(service.list()).toHaveLength(1);
  });

  it('create() rejects a missing/blank required field', () => {
    expect(() =>
      service.create({ name: '', repo_path: '~/x', vault_note: 'X' }),
    ).toThrow(BadRequestException);
    expect(() =>
      service.create({ name: 'X', repo_path: '   ', vault_note: 'X' }),
    ).toThrow(BadRequestException);
    expect(service.list()).toHaveLength(0);
  });

  it('get() returns the matching project', () => {
    const created = service.create({
      name: 'A',
      repo_path: '~/a',
      vault_note: 'A',
    });
    expect(service.get(created.id)).toEqual(created);
  });

  it('get() throws NotFoundException for an unknown id', () => {
    expect(() => service.get(999)).toThrow(NotFoundException);
  });

  it('update() patches only the given fields', () => {
    const created = service.create({
      name: 'A',
      repo_path: '~/a',
      vault_note: 'A',
    });

    const updated = service.update(created.id, { repo_path: '~/a-renamed' });

    expect(updated.name).toBe('A');
    expect(updated.repo_path).toBe('~/a-renamed');
    expect(updated.vault_note).toBe('A');
  });

  it('update() throws NotFoundException for an unknown id', () => {
    expect(() => service.update(999, { name: 'X' })).toThrow(NotFoundException);
  });

  it('update() throws BadRequestException when no fields are given', () => {
    const created = service.create({
      name: 'A',
      repo_path: '~/a',
      vault_note: 'A',
    });
    expect(() => service.update(created.id, {})).toThrow(BadRequestException);
  });

  it('update() rejects blanking out a field', () => {
    const created = service.create({
      name: 'A',
      repo_path: '~/a',
      vault_note: 'A',
    });
    expect(() => service.update(created.id, { name: '' })).toThrow(
      BadRequestException,
    );
  });

  it('remove() deletes the project', () => {
    const created = service.create({
      name: 'A',
      repo_path: '~/a',
      vault_note: 'A',
    });

    service.remove(created.id);

    expect(service.list()).toHaveLength(0);
    expect(() => service.get(created.id)).toThrow(NotFoundException);
  });

  it('remove() keeps a linked chat project but clears its repo link', () => {
    const created = service.create({ name: 'Linked', repo_path: '~/linked', vault_note: 'Linked' });
    const now = new Date();
    const chatProject = db.insert(chatProjects).values({
      name: 'Linked', icon: 'folder', color: 'gray', instructions: '', repo_id: created.id, created_at: now, updated_at: now,
    }).returning().get();

    service.remove(created.id);

    expect(db.select().from(chatProjects).where(eq(chatProjects.id, chatProject.id)).get()?.repo_id).toBeNull();
  });

  it('remove() throws NotFoundException for an unknown id', () => {
    expect(() => service.remove(999)).toThrow(NotFoundException);
  });

  // Amadeus#27 6d-1: a project may also carry a GitHub source.
  describe('github_url / default_branch', () => {
    it('create() accepts a project with a github_url and default_branch', () => {
      const row = service.create({
        name: 'Amadeus',
        repo_path: '~/Documents/amadeus',
        vault_note: 'Projects/Amadeus',
        github_url: 'https://github.com/example-owner/amadeus.git',
        default_branch: 'main',
      });

      expect(row.github_url).toBe('https://github.com/example-owner/amadeus.git');
      expect(row.default_branch).toBe('main');
    });

    it('create() leaves both null for a local-only project (no regression)', () => {
      const row = service.create({
        name: 'A',
        repo_path: '~/a',
        vault_note: 'A',
      });

      expect(row.github_url).toBeNull();
      expect(row.default_branch).toBeNull();
    });

    it('create() rejects default_branch without a github_url', () => {
      expect(() =>
        service.create({
          name: 'A',
          repo_path: '~/a',
          vault_note: 'A',
          default_branch: 'main',
        }),
      ).toThrow(BadRequestException);
    });

    it('create() rejects a blank github_url', () => {
      expect(() =>
        service.create({
          name: 'A',
          repo_path: '~/a',
          vault_note: 'A',
          github_url: '   ',
        }),
      ).toThrow(BadRequestException);
    });

    it('update() can add a github_url and default_branch together to a local-only project', () => {
      const created = service.create({
        name: 'A',
        repo_path: '~/a',
        vault_note: 'A',
      });

      const updated = service.update(created.id, {
        github_url: 'https://github.com/a/b.git',
        default_branch: 'main',
      });

      expect(updated.github_url).toBe('https://github.com/a/b.git');
      expect(updated.default_branch).toBe('main');
    });

    it('update() allows patching only default_branch when github_url is already set on the row', () => {
      const created = service.create({
        name: 'A',
        repo_path: '~/a',
        vault_note: 'A',
        github_url: 'https://github.com/a/b.git',
        default_branch: 'main',
      });

      const updated = service.update(created.id, { default_branch: 'develop' });

      expect(updated.github_url).toBe('https://github.com/a/b.git');
      expect(updated.default_branch).toBe('develop');
    });

    it('update() rejects setting default_branch on a project with no github_url at all', () => {
      const created = service.create({
        name: 'A',
        repo_path: '~/a',
        vault_note: 'A',
      });

      expect(() =>
        service.update(created.id, { default_branch: 'main' }),
      ).toThrow(BadRequestException);
    });
  });

  // Amadeus#27 6d-2: a registered environment retrieving what it needs to
  // clone a project's GitHub source.
  describe('cloneCredential()', () => {
    function registerEnvironment(id: string, identity: RequestIdentity) {
      environments.register(
        id,
        { name: id, kind: 'vps', capabilities: {} },
        identity,
      );
    }

    it('rejects a project with no github_url (nothing to clone)', () => {
      registerEnvironment('vps-1', LEGACY);
      const project = service.create({
        name: 'A',
        repo_path: '~/a',
        vault_note: 'A',
      });

      expect(() =>
        service.cloneCredential(project.id, 'vps-1', LEGACY),
      ).toThrow(BadRequestException);
    });

    it('rejects an identity not entitled to act as the named environment', () => {
      const phone: RequestIdentity = { kind: 'device', id: 'phone-1', name: 'Phone' };
      registerEnvironment('vps-1', LEGACY); // operator-registered, device_id null
      const project = service.create({
        name: 'A',
        repo_path: '~/a',
        vault_note: 'A',
        github_url: 'https://github.com/a/b.git',
      });

      expect(() =>
        service.cloneCredential(project.id, 'vps-1', phone),
      ).toThrow(ForbiddenException);
    });

    it('rejects a person\'s own login session, even for an environment it actually manages', () => {
      const person: RequestIdentity = { kind: 'user', id: 'u1', name: 'Ada' };
      registerEnvironment('vps-1', person);
      const project = service.create({
        name: 'A',
        repo_path: '~/a',
        vault_note: 'A',
        github_url: 'https://github.com/a/b.git',
      });

      expect(() =>
        service.cloneCredential(project.id, 'vps-1', person),
      ).toThrow(ForbiddenException);
    });

    it('rejects when GitHub was never connected (no stored token)', () => {
      registerEnvironment('vps-1', LEGACY);
      const project = service.create({
        name: 'A',
        repo_path: '~/a',
        vault_note: 'A',
        github_url: 'https://github.com/a/b.git',
      });

      expect(() =>
        service.cloneCredential(project.id, 'vps-1', LEGACY),
      ).toThrow(UnauthorizedException);
    });

    it('returns repo_url/oauth_token/default_branch for a legacy-authenticated registered environment', () => {
      registerEnvironment('vps-1', LEGACY);
      tokenStore.save({
        access_token: 'ghu_test123',
        token_type: 'bearer',
        scope: 'repo',
        created_at: '2026-09-18T00:00:00.000Z',
      });
      const project = service.create({
        name: 'A',
        repo_path: '~/a',
        vault_note: 'A',
        github_url: 'https://github.com/a/b.git',
        default_branch: 'main',
      });

      const credential = service.cloneCredential(project.id, 'vps-1', LEGACY);

      expect(credential).toEqual({
        repo_url: 'https://github.com/a/b.git',
        oauth_token: 'ghu_test123',
        default_branch: 'main',
      });
    });

    it('returns a credential for the specific device paired to the environment', () => {
      const laptop: RequestIdentity = { kind: 'device', id: 'laptop-1', name: 'Laptop' };
      registerEnvironment('pc-1', laptop);
      tokenStore.save({
        access_token: 'ghu_test123',
        token_type: 'bearer',
        scope: 'repo',
        created_at: '2026-09-18T00:00:00.000Z',
      });
      const project = service.create({
        name: 'A',
        repo_path: '~/a',
        vault_note: 'A',
        github_url: 'https://github.com/a/b.git',
      });

      const credential = service.cloneCredential(project.id, 'pc-1', laptop);
      expect(credential.oauth_token).toBe('ghu_test123');
    });

    it('rejects an unknown environment_id', () => {
      const project = service.create({
        name: 'A',
        repo_path: '~/a',
        vault_note: 'A',
        github_url: 'https://github.com/a/b.git',
      });

      expect(() =>
        service.cloneCredential(project.id, 'ghost', LEGACY),
      ).toThrow(NotFoundException);
    });

    it('rejects an unknown project id', () => {
      registerEnvironment('vps-1', LEGACY);
      expect(() => service.cloneCredential(999, 'vps-1', LEGACY)).toThrow(
        NotFoundException,
      );
    });
  });
});
