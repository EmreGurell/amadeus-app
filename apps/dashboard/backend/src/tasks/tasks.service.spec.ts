import {
  BadRequestException,
  ConflictException,
  NotFoundException,
  UnauthorizedException,
} from '@nestjs/common';
import { eq } from 'drizzle-orm';
import { createDb, type DrizzleDb } from '../db/client';
import { agents, environments, projects } from '../db/schema';
import { EventsService } from '../events/events.service';
import type { StoredToken, TokenStoreService } from '../github-auth/token-store.service';
import {
  INDETERMINATE_LEASE_MESSAGE,
  TASK_CANCELLED,
  TASK_LEASE_MS,
  TasksService,
} from './tasks.service';

describe('TasksService', () => {
  let db: DrizzleDb;
  let service: TasksService;
  let events: EventsService;
  // Amadeus#27 6e-3: push()'s only dependency besides the gateway/GitHub
  // fetch calls - a mutable stand-in so push() tests can set/clear a token
  // without touching the real ~/.amadeus/dashboard/github-token.json file.
  let storedToken: StoredToken | null;
  let tokenStore: TokenStoreService;

  beforeEach(() => {
    db = createDb(':memory:');
    events = new EventsService(db);
    storedToken = null;
    tokenStore = {
      read: () => storedToken,
      save: (token: StoredToken) => {
        storedToken = token;
      },
      clear: () => {
        storedToken = null;
      },
    } as TokenStoreService;
    const agentTimestamp = new Date();
    db.insert(agents).values(['hera', 'sage'].map((id) => ({
      id,
      name: id,
      persona: 'p',
      task: 't',
      brand: 'claude',
      created_at: agentTimestamp,
      updated_at: agentTimestamp,
    }))).run();
    service = new TasksService(db, events, tokenStore);
  });

  afterEach(() => {
    jest.restoreAllMocks();
    delete process.env.AMADEUS_GATEWAY_URL;
    delete process.env.AMADEUS_GATEWAY_TOKEN;
  });

  it('list() returns an empty array on a fresh database', () => {
    expect(service.list()).toEqual([]);
  });

  it('verificationProfiles() proxies safe profile metadata from the gateway', async () => {
    process.env.AMADEUS_GATEWAY_URL = 'http://gateway.internal';
    process.env.AMADEUS_GATEWAY_TOKEN = 'machine-secret';
    const response = [
      {
        id: 'code-safe',
        agent_id: 'coder',
        changed_files: ['value.txt'],
      },
    ];
    jest.spyOn(global, 'fetch').mockResolvedValue({
      ok: true,
      json: async () => response,
    } as Response);

    await expect(service.verificationProfiles()).resolves.toEqual(response);
    expect(fetch).toHaveBeenCalledWith(
      'http://gateway.internal/v1/task-verification-profiles',
      { headers: { Authorization: 'Bearer machine-secret' } },
    );
  });

  // Amadeus#27 6e-2: proxying a task's diff from whichever gateway actually
  // ran it.
  describe('diff()', () => {
    it('proxies the gateway response verbatim, with path/from from the task row', async () => {
      process.env.AMADEUS_GATEWAY_URL = 'http://gateway.internal';
      process.env.AMADEUS_GATEWAY_TOKEN = 'machine-secret';
      const task = service.create({ prompt: 'work' });
      service.patch(task.id, {
        worktree_path: '/srv/amadeus/work/room-1',
        branch_name: 'room-1',
        start_commit_sha: 'abc123deadbeef',
      });
      const gatewayResponse = {
        files: [{ path: 'a.txt', status: 'M' }],
        files_truncated: false,
        diff: '--- a/a.txt\n+++ b/a.txt\n',
        diff_truncated: false,
      };
      jest.spyOn(global, 'fetch').mockResolvedValue({
        ok: true,
        json: async () => gatewayResponse,
      } as Response);

      await expect(service.diff(task.id)).resolves.toEqual(gatewayResponse);
      expect(fetch).toHaveBeenCalledWith(
        'http://gateway.internal/v1/worktree-diff?path=%2Fsrv%2Famadeus%2Fwork%2Froom-1&from=abc123deadbeef',
        { headers: { Authorization: 'Bearer machine-secret' } },
      );
    });

    it('rejects a task with no worktree_path yet (single-mode, never dispatched)', async () => {
      const task = service.create({ prompt: 'work' });
      await expect(service.diff(task.id)).rejects.toThrow(BadRequestException);
    });

    it('rejects a task with a worktree_path but no start_commit_sha (a continuation)', async () => {
      const task = service.create({ prompt: 'work' });
      service.patch(task.id, { worktree_path: '/srv/amadeus/work/room-1' });
      await expect(service.diff(task.id)).rejects.toThrow(BadRequestException);
    });

    it('surfaces a gateway error as BadGatewayException rather than a raw fetch failure', async () => {
      const task = service.create({ prompt: 'work' });
      service.patch(task.id, {
        worktree_path: '/srv/amadeus/work/room-1',
        branch_name: 'room-1',
        start_commit_sha: 'abc123deadbeef',
      });
      jest.spyOn(global, 'fetch').mockResolvedValue({
        ok: false,
        status: 502,
        text: async () => 'worktree gone',
      } as Response);

      await expect(service.diff(task.id)).rejects.toThrow('worktree gone');
    });
  });

  // Amadeus#27 6e-3: push to GitHub + open a PR, full automation (Ada's
  // decision, docs/specs/06e-branch-worktree-diff-pr-tasarim.md).
  describe('push()', () => {
    function seedProject(overrides: { github_url?: string | null; default_branch?: string | null } = {}) {
      // !== undefined (not ??): an explicit `github_url: null` override must
      // stay null, not fall back to the default - `??` would treat null the
      // same as "not provided" and silently undo the override.
      return db
        .insert(projects)
        .values({
          name: 'Amadeus',
          repo_path: '~/amadeus',
          vault_note: 'Amadeus',
          github_url:
            overrides.github_url !== undefined
              ? overrides.github_url
              : 'https://github.com/acme/amadeus',
          default_branch:
            overrides.default_branch !== undefined ? overrides.default_branch : 'main',
        })
        .returning()
        .get();
    }

    // Amadeus#27 6e-3 review finding: push() rejects anything short of a
    // full done review (see the status check in push()), so a fixture
    // meant to exercise push()'s success paths must drive the task through
    // the REAL patch -> review(accepted) flow, not just set worktree_path/
    // branch_name and stop.
    function seedLoopTaskWithWorktree(projectId: number) {
      const task = service.create({
        prompt: 'work',
        mode: 'loop',
        project_id: projectId,
        target_agent_id: 'hera',
      });
      service.patch(task.id, {
        worktree_path: '/srv/amadeus/work/room-1',
        branch_name: 'room-1',
        start_commit_sha: 'abc123deadbeef',
      });
      const pendingReview = service.patch(task.id, { status: 'done' });
      return service.review(task.id, {
        accepted: true,
        evidence: 'independently reviewed',
        expected_updated_at: pendingReview.updated_at.toISOString(),
      });
    }

    function mockGatewayAndGithubFetch(prResponse: Partial<Response> & { status: number }) {
      return jest.spyOn(global, 'fetch').mockImplementation(async (url, init: any) => {
        const href = String(url);
        if (href.includes('/v1/worktree-push')) {
          return { ok: true, status: 200, text: async () => '' } as Response;
        }
        if (href.includes('api.github.com')) {
          return { ok: prResponse.status >= 200 && prResponse.status < 300, ...prResponse } as Response;
        }
        throw new Error(`unexpected fetch: ${href}`);
      });
    }

    it('pushes via the gateway then opens a PR, returning its url/number', async () => {
      process.env.AMADEUS_GATEWAY_URL = 'http://gateway.internal';
      process.env.AMADEUS_GATEWAY_TOKEN = 'machine-secret';
      const project = seedProject();
      const task = seedLoopTaskWithWorktree(project.id);
      storedToken = { access_token: 'gh-token', token_type: 'bearer', scope: 'repo', created_at: new Date().toISOString() };

      const fetchMock = jest.spyOn(global, 'fetch').mockImplementation(async (url, init: any) => {
        const href = String(url);
        if (href.includes('/v1/worktree-push')) {
          expect(href).toBe('http://gateway.internal/v1/worktree-push');
          expect(init.headers.Authorization).toBe('Bearer machine-secret');
          expect(JSON.parse(init.body)).toEqual({
            path: '/srv/amadeus/work/room-1',
            branch: 'room-1',
            repo_url: 'https://github.com/acme/amadeus',
            oauth_token: 'gh-token',
          });
          return { ok: true, status: 200, text: async () => '' } as Response;
        }
        expect(href).toBe('https://api.github.com/repos/acme/amadeus/pulls');
        expect(init.headers.Authorization).toBe('Bearer gh-token');
        expect(JSON.parse(init.body)).toMatchObject({ head: 'room-1', base: 'main' });
        return {
          ok: true,
          status: 201,
          json: async () => ({ html_url: 'https://github.com/acme/amadeus/pull/7', number: 7 }),
        } as Response;
      });

      await expect(service.push(task.id)).resolves.toEqual({
        pushed: true,
        pr_url: 'https://github.com/acme/amadeus/pull/7',
        pr_number: 7,
      });
      expect(fetchMock).toHaveBeenCalledTimes(2);
    });

    it('rejects a task with no worktree_path/branch_name yet', async () => {
      const project = seedProject();
      const task = service.create({
        prompt: 'work', mode: 'loop', project_id: project.id, target_agent_id: 'hera',
      });
      await expect(service.push(task.id)).rejects.toThrow(BadRequestException);
    });

    it('rejects a task with no project_id', async () => {
      const task = service.create({ prompt: 'work' });
      service.patch(task.id, { worktree_path: '/srv/x/room-1', branch_name: 'room-1' });
      await expect(service.push(task.id)).rejects.toThrow(BadRequestException);
    });

    it('rejects a project with no github_url', async () => {
      const project = seedProject({ github_url: null });
      const task = seedLoopTaskWithWorktree(project.id);
      await expect(service.push(task.id)).rejects.toThrow(BadRequestException);
    });

    // Amadeus#27 6e-3 review finding: @ReviewerOnly() is a role check, not
    // a workflow-state check - without this, a reviewer-credentialed
    // caller could push and open a real PR for work still running or
    // pending review, relying only on the frontend's task.status === "done"
    // gate (which is UI-only, not enforcement).
    it('rejects a task whose worktree/branch is recorded but has not been reviewed yet', async () => {
      const project = seedProject();
      const task = service.create({
        prompt: 'work', mode: 'loop', project_id: project.id, target_agent_id: 'hera',
      });
      service.patch(task.id, {
        worktree_path: '/srv/amadeus/work/room-1', branch_name: 'room-1', start_commit_sha: 'abc',
      });
      // status is still 'running' here - claim()/heartbeat() would be the
      // normal path, irrelevant to this check; the point is push() must
      // reject anything short of a completed, accepted review.
      await expect(service.push(task.id)).rejects.toThrow(ConflictException);
    });

    it('rejects a task whose review was rejected (status error)', async () => {
      const project = seedProject();
      const task = service.create({
        prompt: 'work', mode: 'loop', project_id: project.id, target_agent_id: 'hera',
      });
      service.patch(task.id, {
        worktree_path: '/srv/amadeus/work/room-1', branch_name: 'room-1', start_commit_sha: 'abc',
      });
      const pendingReview = service.patch(task.id, { status: 'done' });
      service.review(task.id, {
        accepted: false,
        evidence: 'tests failed',
        expected_updated_at: pendingReview.updated_at.toISOString(),
      });
      await expect(service.push(task.id)).rejects.toThrow(ConflictException);
    });

    it('rejects when GitHub was never connected', async () => {
      const project = seedProject();
      const task = seedLoopTaskWithWorktree(project.id);
      // storedToken stays null (beforeEach default) - never connected.
      await expect(service.push(task.id)).rejects.toThrow(
        "GitHub'a bağlı değil - önce cihaz akışını tamamlayın",
      );
    });

    it('surfaces a gateway push failure as BadGatewayException, never reaching GitHub', async () => {
      const project = seedProject();
      const task = seedLoopTaskWithWorktree(project.id);
      storedToken = { access_token: 'gh-token', token_type: 'bearer', scope: 'repo', created_at: new Date().toISOString() };
      const fetchMock = jest.spyOn(global, 'fetch').mockResolvedValue({
        ok: false, status: 502, text: async () => 'worktree gone',
      } as Response);

      await expect(service.push(task.id)).rejects.toThrow('worktree gone');
      expect(fetchMock).toHaveBeenCalledTimes(1);
    });

    it('surfaces a non-422 GitHub PR-create failure as BadGatewayException', async () => {
      const project = seedProject();
      const task = seedLoopTaskWithWorktree(project.id);
      storedToken = { access_token: 'gh-token', token_type: 'bearer', scope: 'repo', created_at: new Date().toISOString() };
      mockGatewayAndGithubFetch({ status: 500, text: async () => 'server error' } as never);

      await expect(service.push(task.id)).rejects.toThrow('server error');
    });

    it('clears the stored token and throws Unauthorized on a 401 from GitHub', async () => {
      const project = seedProject();
      const task = seedLoopTaskWithWorktree(project.id);
      storedToken = { access_token: 'expired-token', token_type: 'bearer', scope: 'repo', created_at: new Date().toISOString() };
      mockGatewayAndGithubFetch({ status: 401 } as never);

      await expect(service.push(task.id)).rejects.toThrow(UnauthorizedException);
      expect(storedToken).toBeNull();
    });

    // A retried push (network blip, a second click) makes GitHub reject a
    // second POST /pulls with 422 for a branch that already has an open
    // PR - that is the same PR this call would have created, not a failure.
    it('treats a 422 (PR already exists) as success by looking up the existing open PR', async () => {
      process.env.AMADEUS_GATEWAY_URL = 'http://gateway.internal';
      const project = seedProject();
      const task = seedLoopTaskWithWorktree(project.id);
      storedToken = { access_token: 'gh-token', token_type: 'bearer', scope: 'repo', created_at: new Date().toISOString() };

      jest.spyOn(global, 'fetch').mockImplementation(async (url, init: any) => {
        const href = String(url);
        if (href.includes('/v1/worktree-push')) {
          return { ok: true, status: 200, text: async () => '' } as Response;
        }
        if (init?.method === 'POST' && href.includes('/pulls')) {
          return { ok: false, status: 422, text: async () => 'already exists' } as Response;
        }
        // The existing-PR lookup: GET .../pulls?head=owner:branch&state=open
        expect(href).toContain('head=acme%3Aroom-1');
        expect(href).toContain('state=open');
        return {
          ok: true,
          status: 200,
          json: async () => [{ html_url: 'https://github.com/acme/amadeus/pull/9', number: 9 }],
        } as Response;
      });

      await expect(service.push(task.id)).resolves.toEqual({
        pushed: true,
        pr_url: 'https://github.com/acme/amadeus/pull/9',
        pr_number: 9,
      });
    });
  });

  it('requires explicit evidence and a fresh review before emitting completion', () => {
    const emitTaskEvent = jest.fn();
    const completeRoutineDelivery = jest.fn();
    const deliverConnectorMessages = jest.fn();
    const reviewedService = new TasksService(db, events, tokenStore, {
      emitTaskEvent,
      completeRoutineDelivery,
      deliverConnectorMessages,
    } as never);
    const task = reviewedService.create({ prompt: 'fix code' });
    const reported = reviewedService.patch(task.id, {
      status: 'done',
      output: 'I could not run tools',
    });
    expect(reported.status).toBe('paused');
    expect(emitTaskEvent).not.toHaveBeenCalledWith(
      'task.finished',
      expect.anything(),
    );
    const review = {
      accepted: true,
      evidence: 'Independent tests passed; diff reviewed',
      expected_updated_at: reported.updated_at.toISOString(),
    };
    expect(() =>
      reviewedService.review(task.id, { ...review, evidence: '' }),
    ).toThrow(BadRequestException);
    expect(() =>
      reviewedService.review(task.id, {
        ...review,
        expected_updated_at: 'stale',
      }),
    ).toThrow(ConflictException);
    expect(reviewedService.review(task.id, review).status).toBe('done');
    expect(completeRoutineDelivery).toHaveBeenCalledTimes(1);
    expect(completeRoutineDelivery).toHaveBeenCalledWith(
      expect.objectContaining({ id: task.id, status: 'done' }),
    );
    expect(emitTaskEvent).toHaveBeenCalledWith(
      'task.finished',
      expect.anything(),
    );
    expect(() => reviewedService.review(task.id, review)).toThrow(
      ConflictException,
    );
  });

  it('reviewAndCleanup() removes the isolated worktree with gateway credentials', async () => {
    process.env.AMADEUS_GATEWAY_URL = 'http://gateway.internal';
    process.env.AMADEUS_GATEWAY_TOKEN = 'machine-secret';
    jest.spyOn(global, 'fetch').mockResolvedValue({
      ok: true,
      status: 204,
    } as Response);
    const created = service.create({
      prompt: 'fix code',
      agent_id: 'coder',
      verification_profile: 'code-safe',
    });
    service.claim({
      runner_id: 'server',
      runner_label: 'server',
      runner: 'desktop',
    });
    const pending = service.patch(created.id, {
      status: 'done',
      output: 'verified',
      worktree_path: '/srv/amadeus/work/verified-task-1',
      runner_id: 'server',
    });

    const reviewed = await service.reviewAndCleanup(created.id, {
      accepted: true,
      evidence: 'Independent diff and tests passed',
      expected_updated_at: pending.updated_at.toISOString(),
    });

    expect(fetch).toHaveBeenCalledWith(
      `http://gateway.internal/v1/task-verification-worktrees/${created.id}`,
      {
        method: 'DELETE',
        headers: { Authorization: 'Bearer machine-secret' },
      },
    );
    expect(reviewed.status).toBe('done');
    expect(reviewed.verification_worktree_cleaned_at).toBeInstanceOf(Date);
    expect(reviewed.verification_worktree_cleanup_error).toBeNull();
  });

  it('keeps the review decision durable when cleanup must be retried', async () => {
    jest.spyOn(global, 'fetch').mockResolvedValue({
      ok: false,
      status: 503,
    } as Response);
    const created = service.create({
      prompt: 'fix code',
      agent_id: 'coder',
      verification_profile: 'code-safe',
    });
    service.claim({
      runner_id: 'server',
      runner_label: 'server',
      runner: 'desktop',
    });
    const pending = service.patch(created.id, {
      status: 'done',
      worktree_path: '/srv/amadeus/work/verified-task-1',
      runner_id: 'server',
    });
    const reviewed = await service.reviewAndCleanup(created.id, {
      accepted: false,
      evidence: 'Diff rejected',
      expected_updated_at: pending.updated_at.toISOString(),
    });

    expect(reviewed.status).toBe('error');
    expect(reviewed.verification_worktree_cleaned_at).toBeNull();
    expect(reviewed.verification_worktree_cleanup_error).toContain('HTTP 503');
  });

  it('keeps a rejected result rejected when its worker retries delivery', () => {
    const created = service.create({ prompt: 'fix code' });
    service.claim({
      runner_id: 'test',
      runner_label: 'test',
      runner: 'desktop',
    });
    const delivery = { status: 'done', output: 'blocked', runner_id: 'test' };
    const pending = service.patch(created.id, delivery);
    const rejected = service.review(created.id, {
      accepted: false,
      evidence: 'No diff and tests fail',
      expected_updated_at: pending.updated_at.toISOString(),
    });
    expect(service.patch(created.id, delivery)).toEqual(rejected);
    expect(rejected.status).toBe('error');
  });

  // --- Amadeus#27 6a-4: change log ---

  it('records the task life cycle but not lease heartbeats', () => {
    const task = service.create({ prompt: 'work' });
    const claimed = service.claim({
      runner_id: 'r1',
      runner_label: 'PC',
      runner: 'desktop',
    })!;
    service.heartbeat(claimed.id, { runner_id: 'r1' });
    service.patch(task.id, { status: 'done', output: 'ok', runner_id: 'r1' });

    expect(events.since(0).events.map((e) => [e.entity_id, e.kind])).toEqual([
      [String(task.id), 'created'],
      [String(task.id), 'updated'],
      [String(task.id), 'updated'],
    ]);
    expect(events.since(0).events.every((e) => e.collection === 'tasks')).toBe(true);
  });

  it('records the abandoned task a claim closes out', () => {
    const start = new Date('2026-09-17T10:00:00.000Z');
    const task = service.create({ prompt: 'work' });
    service.claim({ runner_id: 'r1', runner_label: 'PC' }, start);
    const afterLease = new Date(start.getTime() + TASK_LEASE_MS + 1000);
    const cursor = events.head();

    service.claim({ runner_id: 'r2', runner_label: 'PC2' }, afterLease);

    // One event for the abandoned row; nothing was claimable afterwards.
    expect(events.since(cursor).events.map((e) => [e.entity_id, e.kind])).toEqual([
      [String(task.id), 'updated'],
    ]);
  });

  it('create() inserts a task with status=pending and a generated session_id', () => {
    const row = service.create({ prompt: 'do the thing' });

    expect(row.id).toEqual(expect.any(Number));
    expect(row.prompt).toBe('do the thing');
    expect(row.status).toBe('pending');
    expect(row.requested_agent_id).toBeNull();
    expect(row.verification_profile).toBeNull();
    expect(row.runner).toBe('desktop');
    expect(row.pre_approved).toEqual([]);
    expect(row.attempts).toBe(0);
    expect(row.session_id).toEqual(expect.any(String));
    expect(row.session_id.length).toBeGreaterThan(0);
    expect(service.list()).toHaveLength(1);
  });

  it('create() stores an explicit agent_id as requested_agent_id', () => {
    const row = service.create({ prompt: 'do the thing', agent_id: 'hera' });
    expect(row.requested_agent_id).toBe('hera');
  });

  it('create() stores an explicit task verification profile', () => {
    const row = service.create({
      prompt: 'do the thing',
      agent_id: 'hera',
      verification_profile: 'typescript-safe',
      runner: 'server',
    });
    expect(row.verification_profile).toBe('typescript-safe');
  });

  it('create() rejects a missing/blank prompt', () => {
    expect(() => service.create({ prompt: '' })).toThrow(BadRequestException);
    expect(() => service.create({ prompt: '   ' })).toThrow(
      BadRequestException,
    );
    expect(service.list()).toHaveLength(0);
  });

  it('create() rejects a blank agent_id when given', () => {
    expect(() => service.create({ prompt: 'x', agent_id: '   ' })).toThrow(
      BadRequestException,
    );
  });

  it('create() rejects a blank verification profile', () => {
    expect(() =>
      service.create({ prompt: 'x', verification_profile: '   ' }),
    ).toThrow(BadRequestException);
  });

  it('two create() calls get distinct session_ids', () => {
    const a = service.create({ prompt: 'a' });
    const b = service.create({ prompt: 'b' });
    expect(a.session_id).not.toBe(b.session_id);
  });

  it('get() returns the matching task', () => {
    const created = service.create({ prompt: 'x' });
    expect(service.get(created.id)).toEqual(created);
  });

  it('get() throws NotFoundException for an unknown id', () => {
    expect(() => service.get(999)).toThrow(NotFoundException);
  });

  it('list(status) filters by status', () => {
    const pending = service.create({ prompt: 'pending one' });
    const other = service.create({ prompt: 'will become done' });
    service.patch(other.id, { status: 'done', output: 'ok' });

    expect(service.list('pending').map((t) => t.id)).toEqual([pending.id]);
    expect(service.list('done')).toEqual([]);
    expect(service.list('paused').map((t) => t.id)).toEqual([other.id]);
  });

  it('claim() updates status and lease metadata', () => {
    const created = service.create({ prompt: 'x' });
    const now = new Date('2026-01-01T00:00:00.000Z');
    const updated = service.claim(
      { runner_id: 'mac-1', runner_label: "Ada'nin MacBook'u" },
      now,
    )!;

    expect(updated.status).toBe('running');
    expect(updated.id).toBe(created.id);
    expect(updated.runner_id).toBe('mac-1');
    expect(updated.runner_label).toBe("Ada'nin MacBook'u");
    expect(updated.claimed_at).toEqual(now);
    expect(updated.lease_expires_at?.getTime()).toBe(
      now.getTime() + TASK_LEASE_MS,
    );
    expect(updated.attempts).toBe(1);
    expect(updated.completed_at).toBeNull();
  });

  it('claim() has exactly one winner for one pending task', () => {
    const created = service.create({ prompt: 'only once' });
    const claims = Array.from({ length: 8 }, (_, index) =>
      service.claim({
        runner_id: `runner-${index}`,
        runner_label: `Runner ${index}`,
      }),
    ).filter((task) => task !== undefined);

    expect(claims).toHaveLength(1);
    expect(claims[0]?.id).toBe(created.id);
    expect(service.get(created.id).attempts).toBe(1);
  });

  it('desktop gateway and legacy poller cannot claim the same task', () => {
    const task = service.create({ prompt: 'one execution', runner: 'desktop' });
    const gateway = service.claim({ runner_id: 'gateway', runner_label: 'Gateway', runner: 'desktop' });
    const legacy = service.claim({ runner_id: 'legacy', runner_label: 'Electron', runner: 'desktop' });
    expect(gateway?.id).toBe(task.id);
    expect(legacy).toBeUndefined();
    expect(service.get(task.id).attempts).toBe(1);
  });

  it('desktop cannot claim server-only tasks', () => {
    const task = service.create({ prompt: 'server task', runner: 'server' });
    expect(service.claim({ runner_id: 'pc', runner_label: 'PC', runner: 'desktop' })).toBeUndefined();
    expect(service.get(task.id).status).toBe('pending');
    expect(service.claim({ runner_id: 'server', runner_label: 'Server', runner: 'server' })?.id).toBe(task.id);
  });

  it('patch() rejects pending -> running because only claim can acquire ownership', () => {
    const created = service.create({ prompt: 'x' });
    expect(() => service.patch(created.id, { status: 'running' })).toThrow(
      ConflictException,
    );
  });

  it('cancel() closes only an unclaimed task and is retry-safe', () => {
    const created = service.create({ prompt: 'never run this' });
    const cancelled = service.cancel(created.id);

    expect(cancelled).toMatchObject({
      status: 'error',
      error_message: TASK_CANCELLED,
      completed_at: expect.any(Date),
    });
    expect(service.cancel(created.id)).toEqual(cancelled);
  });

  it('cancel() refuses a task after a runner has claimed it', () => {
    const created = service.create({ prompt: 'already running' });
    service.claim({ runner_id: 'owner', runner_label: 'Owner' });

    expect(() => service.cancel(created.id)).toThrow(ConflictException);
  });

  it('heartbeat extends only the current owner lease', () => {
    const created = service.create({ prompt: 'x' });
    service.claim({ runner_id: 'owner', runner_label: 'Owner' });
    const now = new Date('2026-01-01T00:10:00.000Z');

    expect(() =>
      service.heartbeat(created.id, { runner_id: 'stranger' }, now),
    ).toThrow(ConflictException);
    expect(
      service
        .heartbeat(created.id, { runner_id: 'owner' }, now)
        .lease_expires_at?.getTime(),
    ).toBe(now.getTime() + TASK_LEASE_MS);
  });

  // QA-1: süresi dolan kira artık ikinci bir yürütücüye devredilmiyor. İlk
  // yürütücü işi bitirip yalnız raporu kaybetmiş olabilir; aynı görevi
  // yeniden yürütmek onun tüm yan etkilerini tekrarlar.
  it('closes an expired lease as indeterminate instead of handing it to another runner', () => {
    const start = new Date('2026-01-01T00:00:00.000Z');
    const created = service.create({ prompt: 'x' });
    service.claim({ runner_id: 'old', runner_label: 'Old' }, start);

    const afterExpiry = new Date(start.getTime() + TASK_LEASE_MS);
    expect(
      service.claim({ runner_id: 'new', runner_label: 'New' }, afterExpiry),
    ).toBeUndefined();

    const abandoned = service.get(created.id);
    expect(abandoned).toMatchObject({
      status: 'error',
      error_message: INDETERMINATE_LEASE_MESSAGE,
      attempts: 1,
      lease_expires_at: null,
    });

    // Yeni yürütücü satıra yazamaz; sonucu geç ulaşan asıl yürütücü yazabilir
    // ve belirsiz kaydı gerçek sonucuyla düzeltir.
    expect(() =>
      service.patch(created.id, { status: 'done', runner_id: 'new' }),
    ).toThrow(ConflictException);
    expect(
      service.patch(created.id, {
        status: 'done',
        output: 'geç ulaşan sonuç',
        runner_id: 'old',
      }),
    ).toMatchObject({ status: 'paused', output: 'geç ulaşan sonuç' });
  });

  it('never reclaims an abandoned task on later polls either', () => {
    const start = new Date('2026-01-01T00:00:00.000Z');
    service.create({ prompt: 'bir kez yürütüldü' });
    service.claim({ runner_id: 'old', runner_label: 'Old' }, start);

    let now = new Date(start.getTime() + TASK_LEASE_MS);
    for (let poll = 0; poll < 3; poll += 1) {
      expect(
        service.claim({ runner_id: `runner-${poll}`, runner_label: 'R' }, now),
      ).toBeUndefined();
      now = new Date(now.getTime() + TASK_LEASE_MS);
    }
  });

  it('filters claims by runner and lets any run on either kind', () => {
    const desktop = service.create({ prompt: 'desktop task' });
    const any = service.create({ prompt: 'portable task', runner: 'any' });

    expect(
      service.claim({
        runner_id: 'server-1',
        runner_label: 'Server',
        runner: 'server',
      })?.id,
    ).toBe(any.id);
    expect(service.get(desktop.id).status).toBe('pending');
    expect(
      service.claim({
        runner_id: 'desktop-1',
        runner_label: 'Desktop',
        runner: 'desktop',
      })?.id,
    ).toBe(desktop.id);
  });

  it('stores pre_approved and warns without rejecting complex bash entries', () => {
    const row = service.create({
      prompt: 'night task',
      pre_approved: ['write_file:*', 'bash:git status && git log'],
    }) as ReturnType<TasksService['create']> & { warnings: string[] };

    expect(row.pre_approved).toEqual([
      'write_file:*',
      'bash:git status && git log',
    ]);
    expect(row.warnings).toHaveLength(1);
  });

  it('patch() to done retains output but awaits independent review', () => {
    const created = service.create({ prompt: 'x' });
    const updated = service.patch(created.id, {
      status: 'done',
      assigned_agent_id: 'hera',
      account_id: 'claude-1',
      output: 'hello from hera',
    });

    expect(updated.status).toBe('paused');
    expect(updated.assigned_agent_id).toBe('hera');
    expect(updated.account_id).toBe('claude-1');
    expect(updated.output).toBe('hello from hera');
    expect(updated.completed_at).toBeNull();
  });

  it('patch() to error sets completed_at and stores error_message', () => {
    const created = service.create({ prompt: 'x' });
    const updated = service.patch(created.id, {
      status: 'error',
      error_message: 'gateway unreachable',
    });

    expect(updated.status).toBe('error');
    expect(updated.error_message).toBe('gateway unreachable');
    expect(updated.completed_at).not.toBeNull();
  });

  it('patch() rejects an unknown status value', () => {
    const created = service.create({ prompt: 'x' });
    expect(() => service.patch(created.id, { status: 'bogus' })).toThrow(
      BadRequestException,
    );
  });

  it('patch() throws NotFoundException for an unknown id', () => {
    expect(() => service.patch(999, { status: 'running' })).toThrow(
      NotFoundException,
    );
  });

  // Amadeus#8 - mode:'loop' tasks (CEO/coder/QA each filled by a chosen
  // agent, working in a fresh or continued worktree).
  describe('mode: loop', () => {
    function makeProject() {
      return db
        .insert(projects)
        .values({
          name: 'Amadeus',
          repo_path: '~/Documents/amadeus',
          vault_note: 'Projects/Amadeus',
        })
        .returning()
        .get();
    }

    it('create() with project_id inserts a loop task with a target agent', () => {
      const project = makeProject();
      const row = service.create({
        prompt: 'ship the feature',
        mode: 'loop',
        project_id: project.id,
        target_agent_id: 'sage',
      });

      expect(row.mode).toBe('loop');
      expect(row.project_id).toBe(project.id);
      expect(row.target_agent_id).toBe('sage');
      expect(row.requested_agent_id).toBeNull();
      expect(row.continue_of_task_id).toBeNull();
    });

    it('create() rejects a missing or disabled loop target', () => {
      const project = makeProject();
      db.delete(agents).where(eq(agents.id, 'hera')).run();
      expect(() => service.create({
        prompt: 'missing target', mode: 'loop', project_id: project.id, target_agent_id: 'hera',
      })).toThrow('target_agent_id geçersiz');

      db.update(agents).set({ disabled: true }).where(eq(agents.id, 'sage')).run();
      expect(() => service.create({
        prompt: 'disabled target', mode: 'loop', project_id: project.id, target_agent_id: 'sage',
      })).toThrow('target_agent_id devre dışı');
    });

    it('create() with continue_of_task_id reuses an earlier paused loop task', () => {
      const project = makeProject();
      const first = service.create({
        prompt: 'first attempt',
        mode: 'loop',
        project_id: project.id,
        target_agent_id: 'sage',
      });
      service.patch(first.id, {
        status: 'paused',
        worktree_path: '/home/.amadeus/work/task-1',
      });

      const second = service.create({
        prompt: 'continue where it left off',
        mode: 'loop',
        continue_of_task_id: first.id,
        target_agent_id: 'sage',
      });

      expect(second.continue_of_task_id).toBe(first.id);
      expect(second.project_id).toBeNull();
    });

    it('create() rejects loop tasks missing a target agent', () => {
      const project = makeProject();
      expect(() =>
        service.create({
          prompt: 'x',
          mode: 'loop',
          project_id: project.id,
        }),
      ).toThrow(BadRequestException);
    });

    it('create() rejects a verification profile on loop tasks', () => {
      const project = makeProject();
      expect(() =>
        service.create({
          prompt: 'x',
          mode: 'loop',
          project_id: project.id,
          target_agent_id: 'sage',
          verification_profile: 'typescript-safe',
        }),
      ).toThrow(BadRequestException);
    });

    it('create() rejects loop tasks with neither project_id nor continue_of_task_id', () => {
      expect(() =>
        service.create({
          prompt: 'x',
          mode: 'loop',
          target_agent_id: 'sage',
        }),
      ).toThrow(BadRequestException);
    });

    it('create() rejects loop tasks with both project_id and continue_of_task_id', () => {
      const project = makeProject();
      const first = service.create({
        prompt: 'first',
        mode: 'loop',
        project_id: project.id,
        target_agent_id: 'sage',
      });
      service.patch(first.id, {
        status: 'paused',
        worktree_path: '/home/.amadeus/work/task-1',
      });

      expect(() =>
        service.create({
          prompt: 'x',
          mode: 'loop',
          project_id: project.id,
          continue_of_task_id: first.id,
          target_agent_id: 'sage',
        }),
      ).toThrow(BadRequestException);
    });

    it('create() rejects an unknown project_id', () => {
      expect(() =>
        service.create({
          prompt: 'x',
          mode: 'loop',
          project_id: 9999,
          target_agent_id: 'sage',
        }),
      ).toThrow(BadRequestException);
    });

    it('create() rejects continue_of_task_id pointing at a task with no worktree_path', () => {
      const single = service.create({ prompt: 'a plain single task' });

      expect(() =>
        service.create({
          prompt: 'x',
          mode: 'loop',
          continue_of_task_id: single.id,
          target_agent_id: 'sage',
        }),
      ).toThrow(BadRequestException);
    });

    it('create() rejects mixing agent_id with mode=loop', () => {
      const project = makeProject();
      expect(() =>
        service.create({
          prompt: 'x',
          mode: 'loop',
          agent_id: 'hera',
          project_id: project.id,
          target_agent_id: 'sage',
        }),
      ).toThrow(BadRequestException);
    });

    it('create() rejects target_agent_id with mode=single', () => {
      expect(() =>
        service.create({
          prompt: 'x',
          target_agent_id: 'sage',
        }),
      ).toThrow(BadRequestException);
    });

    it('create() rejects an unknown mode value', () => {
      expect(() => service.create({ prompt: 'x', mode: 'bogus' })).toThrow(
        BadRequestException,
      );
    });

    it('patch() accepts status=paused and worktree_path, without setting completed_at', () => {
      const project = makeProject();
      const row = service.create({
        prompt: 'x',
        mode: 'loop',
        project_id: project.id,
        target_agent_id: 'sage',
      });
      const updated = service.patch(row.id, {
        status: 'paused',
        worktree_path: '/home/.amadeus/work/task-1',
      });

      expect(updated.status).toBe('paused');
      expect(updated.worktree_path).toBe('/home/.amadeus/work/task-1');
      expect(updated.completed_at).toBeNull();
    });

    // Amadeus#27 6e-1: which branch/commit a loop task's worktree started
    // from, patched in alongside worktree_path on first dispatch.
    it('patch() accepts branch_name and start_commit_sha', () => {
      const project = makeProject();
      const row = service.create({
        prompt: 'x',
        mode: 'loop',
        project_id: project.id,
        target_agent_id: 'sage',
      });
      const updated = service.patch(row.id, {
        worktree_path: '/home/.amadeus/work/task-1',
        branch_name: 'room-loop-1',
        start_commit_sha: 'abc123deadbeef',
      });

      expect(updated.branch_name).toBe('room-loop-1');
      expect(updated.start_commit_sha).toBe('abc123deadbeef');
    });

    it('patch() leaves branch_name/start_commit_sha untouched when not sent', () => {
      const project = makeProject();
      const row = service.create({
        prompt: 'x',
        mode: 'loop',
        project_id: project.id,
        target_agent_id: 'sage',
      });
      service.patch(row.id, {
        worktree_path: '/home/.amadeus/work/task-1',
        branch_name: 'room-loop-1',
        start_commit_sha: 'abc123deadbeef',
      });

      // A later, unrelated patch that doesn't mention these fields at all
      // must not blank them out - a continuation task patching a
      // DIFFERENT row is the real scenario this protects, but even a
      // same-row later patch must be safe.
      const updated = service.patch(row.id, { account_id: 'claude-1' });

      expect(updated.branch_name).toBe('room-loop-1');
      expect(updated.start_commit_sha).toBe('abc123deadbeef');
    });
  });

  // Amadeus#27 6c-2: pinning a task to one specific registered environment,
  // distinct from `runner`'s coarse desktop/server/any category.
  describe('target_environment_id', () => {
    function makeEnvironment(id: string) {
      const now = new Date();
      return db
        .insert(environments)
        .values({
          id,
          name: id,
          kind: 'vps',
          capabilities: JSON.stringify({}),
          registered_at: now,
          last_heartbeat_at: now,
        })
        .returning()
        .get();
    }

    it('create() rejects an unknown target_environment_id', () => {
      expect(() =>
        service.create({ prompt: 'work', target_environment_id: 'ghost' }),
      ).toThrow(BadRequestException);
    });

    it('create() accepts a target_environment_id that names a real environment', () => {
      makeEnvironment('vps-1');
      const row = service.create({
        prompt: 'work',
        target_environment_id: 'vps-1',
      });
      expect(row.target_environment_id).toBe('vps-1');
    });

    it('claim() from the named environment claims a targeted task', () => {
      makeEnvironment('vps-1');
      const task = service.create({
        prompt: 'work',
        target_environment_id: 'vps-1',
      });

      const claimed = service.claim({
        runner_id: 'r1',
        runner_label: 'VPS',
        environment_id: 'vps-1',
      });

      expect(claimed?.id).toBe(task.id);
      expect(claimed?.status).toBe('running');
    });

    it('claim() from a DIFFERENT environment does not claim a targeted task', () => {
      makeEnvironment('vps-1');
      makeEnvironment('vps-2');
      service.create({ prompt: 'work', target_environment_id: 'vps-1' });

      const claimed = service.claim({
        runner_id: 'r2',
        runner_label: 'Other VPS',
        environment_id: 'vps-2',
      });

      expect(claimed).toBeUndefined();
    });

    it('claim() with no environment_id fails closed on a targeted task, but still claims an untargeted one', () => {
      makeEnvironment('vps-1');
      const targeted = service.create({
        prompt: 'targeted',
        target_environment_id: 'vps-1',
      });
      const untargeted = service.create({ prompt: 'untargeted' });

      // Older gateway (or one never given -environment-id) claims once -
      // it must land on the untargeted task, never the one addressed to a
      // specific machine it cannot prove it is.
      const claimed = service.claim({ runner_id: 'r3', runner_label: 'Legacy' });

      expect(claimed?.id).toBe(untargeted.id);
      expect(service.get(targeted.id).status).toBe('pending');
    });

    it('claim() from any environment still claims an untargeted task (unchanged pre-6c-2 behaviour)', () => {
      makeEnvironment('vps-1');
      const task = service.create({ prompt: 'work' });

      const claimed = service.claim({
        runner_id: 'r4',
        runner_label: 'VPS',
        environment_id: 'vps-1',
      });

      expect(claimed?.id).toBe(task.id);
    });
  });
});
