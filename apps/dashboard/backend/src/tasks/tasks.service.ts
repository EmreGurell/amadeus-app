import {
  BadRequestException,
  BadGatewayException,
  ConflictException,
  Inject,
  Injectable,
  NotFoundException,
  Optional,
  UnauthorizedException,
} from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import { and, eq, isNull, lte, or, sql } from 'drizzle-orm';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { tasks, projects, environments, agents, type TaskRow } from '../db/schema';
import { EventsService } from '../events/events.service';
import { RulesService } from '../rules/rules.service';
import type { RequestIdentity } from '../devices/auth-identity';
import {
  assertRunnerCredential,
  parseRoutineNotice,
  runnerIdentityKey,
  type RoutineNoticeReceipt,
  type TaskClaimContext,
} from '../rules/routine-notice';
import { TokenStoreService } from '../github-auth/token-store.service';
import { parsePreApproved, preApprovalWarnings } from './pre-approved';
import {
  REVIEW_PENDING,
  TASK_CANCELLED,
  VERIFICATION_ACCEPTED,
  VERIFICATION_REJECTED,
} from './task-review-markers';
import { gatewayAuthHeaders, gatewayUrl } from '../gateway-client';

export const TASK_STATUSES = [
  'pending',
  'running',
  'paused',
  'done',
  'error',
] as const;
export type TaskStatus = (typeof TASK_STATUSES)[number];

export const TASK_MODES = ['single', 'loop'] as const;
export type TaskMode = (typeof TASK_MODES)[number];

export const RUNNER_TYPES = ['desktop', 'server', 'any'] as const;
export type RunnerType = (typeof RUNNER_TYPES)[number];
export const TASK_LEASE_MS = 5 * 60_000;
export const INDETERMINATE_LEASE_MESSAGE =
  'Yürütücü kirasını yenilemeyi bıraktı: işin tamamlanıp tamamlanmadığı belirsiz. ' +
  'Yan etkileri tekrarlamamak için görev otomatik olarak yeniden dağıtılmadı.';

export interface CreateTaskInput {
  prompt: string;
  agent_id?: string;
  verification_profile?: string;
  // Amadeus#8 loop-mode fields - see the schema.ts doc comment on `tasks`.
  mode?: string;
  project_id?: number;
  target_agent_id?: string;
  continue_of_task_id?: number;
  runner?: string;
  // Amadeus#27 6c-2: pin this task to one SPECIFIC registered environment
  // (environments.id), distinct from `runner`'s coarse desktop/server/any
  // category - see the schema.ts doc comment on tasks.target_environment_id.
  // Undefined/null = today's behaviour (any runner matching `runner` claims
  // it, first past the post).
  target_environment_id?: string;
  pre_approved?: unknown;
}

// Loosely typed on purpose (matches ProjectsService's CreateProjectInput
// convention) - this is unchecked HTTP body input, not a runtime-verified
// shape; status gets its own explicit membership check below.
export interface PatchTaskInput {
  status?: string;
  assigned_agent_id?: string;
  account_id?: string;
  output?: string;
  error_message?: string;
  worktree_path?: string;
  // Amadeus#27 6e-1: set once, alongside worktree_path, on a loop task's
  // first successful dispatch (internal/taskrunner/loop.go's taskPatch -
  // see its own doc comment for why a continuation never sends these).
  branch_name?: string;
  start_commit_sha?: string;
  runner_id?: string;
}

export {
  REVIEW_PENDING,
  TASK_CANCELLED,
  VERIFICATION_ACCEPTED,
  VERIFICATION_REJECTED,
} from './task-review-markers';
export interface ReviewTaskInput {
  accepted: boolean;
  evidence: string;
  expected_updated_at: string;
}

export interface ClaimTaskInput {
  runner_id: string;
  runner_label: string;
  runner?: string;
  // Amadeus#27 6c-2: which registered environment this claim is FROM - the
  // gateway's own -environment-id, when it has centre registration turned
  // on (environment.Config). Absent (older gateways, or one running without
  // -center-url) means this runner can only ever claim untargeted tasks -
  // fails closed, not open, on a task meant for one specific machine.
  environment_id?: string;
}

export interface HeartbeatTaskInput {
  runner_id: string;
}

export interface VerificationProfileView {
  id: string;
  agent_id: string;
  changed_files: string[];
}

// Amadeus#27 6e-2: the gateway's GET /v1/worktree-diff response shape
// (internal/httpapi/worktree_diff.go's worktreeDiffResponse) - proxied
// verbatim, never re-parsed here.
export interface TaskDiffFile {
  path: string;
  status: string;
}

export interface TaskDiffView {
  files: TaskDiffFile[];
  files_truncated: boolean;
  diff: string;
  diff_truncated: boolean;
}

// Amadeus#27 6e-3: what push() hands back once the gateway's `git push`
// succeeded and GitHub's own PR (opened fresh, or an already-open one for
// this branch - see findOpenPullRequest) is known.
export interface TaskPushResult {
  pushed: true;
  pr_url: string;
  pr_number: number;
}

interface GithubPullRequest {
  html_url: string;
  number: number;
}

// Amadeus#27 6e-3: projects.github_url is stored as a plain https:// GitHub
// URL (see ProjectsService's own doc comment on the column) - this pulls
// out the "owner/repo" GitHub's PR API needs, tolerating an optional
// trailing ".git" and slash the same way ProjectsService's own
// cloneCredential path already tolerates it being present or absent.
function parseGithubOwnerRepo(githubUrl: string): { owner: string; repo: string } {
  const match = githubUrl.match(/github\.com[/:]([^/]+)\/([^/]+?)(?:\.git)?\/?$/);
  if (!match) {
    throw new BadRequestException(
      `github_url bir GitHub deposu gibi görünmüyor: ${githubUrl}`,
    );
  }
  return { owner: match[1], repo: match[2] };
}

function assertNonEmptyString(value: unknown, field: string): void {
  if (typeof value !== 'string' || value.trim().length === 0) {
    throw new BadRequestException(`${field} boş olamaz`);
  }
}

function parseRunner(value: unknown): RunnerType {
  const runner = value ?? 'desktop';
  if (!(RUNNER_TYPES as readonly unknown[]).includes(runner)) {
    const displayed = typeof runner === 'string' ? runner : typeof runner;
    throw new BadRequestException(
      `Geçersiz runner: ${displayed} (izinli: ${RUNNER_TYPES.join(', ')})`,
    );
  }
  return runner as RunnerType;
}

function withWarnings<T extends object>(row: T, warnings: string[]) {
  return warnings.length > 0 ? { ...row, warnings } : row;
}

@Injectable()
export class TasksService {
  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    private readonly events: EventsService,
    private readonly tokenStore: TokenStoreService,
    @Optional() private readonly rules?: RulesService,
  ) {}

  // Amadeus#27 6a-4. Task rows are what a phone and the desktop watch most
  // closely, so every status move is in the change log. heartbeat() is the
  // one write that is not: it extends a lease and changes nothing a client
  // displays, and it repeats for the whole life of a running task.
  private recordTask(id: number, kind: 'created' | 'updated' | 'deleted') {
    this.events.record('tasks', String(id), kind);
  }

  list(status?: string): TaskRow[] {
    if (status === undefined) return this.db.select().from(tasks).all();
    return this.db.select().from(tasks).where(eq(tasks.status, status)).all();
  }

  // Whether the rule behind this task treats its result as silent (the review
  // page tells the person nothing will be written).
  silentResult(task: TaskRow): boolean {
    return this.rules?.isSilentResult(task) ?? false;
  }

  get(id: number): TaskRow {
    const row = this.db.select().from(tasks).where(eq(tasks.id, id)).get();
    if (!row) throw new NotFoundException(`Görev bulunamadı: ${id}`);
    return row;
  }

  // Amadeus#27 6e-2: proxies the CLAIMING gateway's own worktree (only that
  // machine has filesystem access to it - see internal/httpapi/
  // worktree_diff.go's own doc comment for why this can never be answered
  // directly by this backend). A task with no worktree_path (single-mode,
  // never dispatched) or no start_commit_sha (a continuation - see 6e-1's
  // PatchTaskInput doc comment) has nothing to diff yet.
  async diff(id: number): Promise<TaskDiffView> {
    const task = this.get(id);
    if (!task.worktree_path || !task.start_commit_sha) {
      throw new BadRequestException(
        `Görev #${id} için diff alınamaz - worktree veya başlangıç commit'i kaydedilmemiş`,
      );
    }
    const query = new URLSearchParams({
      path: task.worktree_path,
      from: task.start_commit_sha,
    });
    const response = await fetch(
      `${gatewayUrl()}/v1/worktree-diff?${query.toString()}`,
      { headers: gatewayAuthHeaders() },
    );
    if (!response.ok) {
      const detail = await response.text();
      throw new BadGatewayException(
        `Gateway diff isteğini reddetti (${response.status}): ${detail}`,
      );
    }
    return (await response.json()) as TaskDiffView;
  }

  // Amadeus#27 6e-3: the write half of "sonuç/diff inceleme -> GitHub
  // üzerinden bilgisayara alma" - the owner's decision (docs/specs/
  // 06e-branch-worktree-diff-pr-tasarim.md) was full automation: push AND
  // open the PR in one action, reusing the same vault OAuth token 6d-2's
  // clone already established (no separate write-scoped credential).
  // Pushes first via the gateway (only it can reach the worktree's actual
  // filesystem - same reason diff() proxies rather than reading directly),
  // then opens the PR through GitHub's own API directly from here (no
  // filesystem involved, nothing to proxy).
  async push(id: number): Promise<TaskPushResult> {
    const task = this.get(id);
    if (!task.worktree_path || !task.branch_name) {
      throw new BadRequestException(
        `Görev #${id} için push yapılamaz - worktree veya branch kaydedilmemiş`,
      );
    }
    if (!task.project_id) {
      throw new BadRequestException(`Görev #${id} bir projeye bağlı değil`);
    }
    const project = this.db
      .select()
      .from(projects)
      .where(eq(projects.id, task.project_id))
      .get();
    if (!project?.github_url) {
      throw new BadRequestException(
        `Görev #${id}'in bağlı olduğu proje bir GitHub kaynağı belirtmiyor (github_url yok)`,
      );
    }
    // Amadeus#27 6e-3 review finding: @ReviewerOnly() is a ROLE check, not a
    // workflow-state check - without this, anyone holding the reviewer
    // credential could push and open a real PR for a task still pending,
    // running, or already rejected (the frontend's task.status === "done"
    // gate on TaskPushAction is UI-only otherwise, not enforcement).
    if (task.status !== 'done') {
      throw new ConflictException(
        `Görev #${id} henüz incelenip kabul edilmedi (status: ${task.status}) - push yalnız kabul edilen sonuçlar için yapılabilir`,
      );
    }
    const token = this.tokenStore.read();
    if (!token) {
      throw new UnauthorizedException(
        "GitHub'a bağlı değil - önce cihaz akışını tamamlayın",
      );
    }

    const pushResponse = await fetch(`${gatewayUrl()}/v1/worktree-push`, {
      method: 'POST',
      headers: { ...gatewayAuthHeaders(), 'Content-Type': 'application/json' },
      body: JSON.stringify({
        path: task.worktree_path,
        branch: task.branch_name,
        repo_url: project.github_url,
        oauth_token: token.access_token,
      }),
    });
    if (!pushResponse.ok) {
      const detail = await pushResponse.text();
      throw new BadGatewayException(
        `Gateway push isteğini reddetti (${pushResponse.status}): ${detail}`,
      );
    }

    const { owner, repo } = parseGithubOwnerRepo(project.github_url);
    const base = project.default_branch ?? 'main';
    const prResponse = await fetch(
      `https://api.github.com/repos/${owner}/${repo}/pulls`,
      {
        method: 'POST',
        headers: {
          Authorization: `Bearer ${token.access_token}`,
          Accept: 'application/vnd.github+json',
          'Content-Type': 'application/json',
        },
        body: JSON.stringify({
          title: `Amadeus görev #${id}: ${task.prompt.slice(0, 72)}`,
          head: task.branch_name,
          base,
          body: (task.output ?? `Amadeus görev #${id}`).slice(0, 4000),
        }),
      },
    );
    if (prResponse.status === 401) {
      this.tokenStore.clear();
      throw new UnauthorizedException(
        "GitHub yetkilendirmesinin süresi doldu - yeniden bağlanın",
      );
    }
    // A branch pushed and already carrying an open PR (a retried push after
    // a network blip, or a second click) makes GitHub reject a second
    // POST with 422 - that is not a failure to report, it is the same PR
    // this call would otherwise have created, so surface it as success.
    if (prResponse.status === 422) {
      const existing = await this.findOpenPullRequest(
        owner,
        repo,
        task.branch_name,
        token.access_token,
      );
      if (existing) {
        return { pushed: true, pr_url: existing.html_url, pr_number: existing.number };
      }
    }
    if (!prResponse.ok) {
      const detail = await prResponse.text();
      throw new BadGatewayException(
        `GitHub PR açma isteği başarısız (${prResponse.status}): ${detail}`,
      );
    }
    const pr = (await prResponse.json()) as GithubPullRequest;
    return { pushed: true, pr_url: pr.html_url, pr_number: pr.number };
  }

  private async findOpenPullRequest(
    owner: string,
    repo: string,
    branch: string,
    accessToken: string,
  ): Promise<GithubPullRequest | null> {
    const query = new URLSearchParams({ head: `${owner}:${branch}`, state: 'open' });
    const response = await fetch(
      `https://api.github.com/repos/${owner}/${repo}/pulls?${query.toString()}`,
      {
        headers: {
          Authorization: `Bearer ${accessToken}`,
          Accept: 'application/vnd.github+json',
        },
      },
    );
    if (!response.ok) return null;
    const list = (await response.json()) as GithubPullRequest[];
    return list[0] ?? null;
  }

  async verificationProfiles(): Promise<VerificationProfileView[]> {
    const response = await fetch(
      `${gatewayUrl()}/v1/task-verification-profiles`,
      { headers: gatewayAuthHeaders() },
    );
    if (!response.ok) {
      const detail = await response.text();
      throw new BadGatewayException(
        `Gateway doğrulama profillerini reddetti (${response.status}): ${detail}`,
      );
    }
    return (await response.json()) as VerificationProfileView[];
  }

  create(input: CreateTaskInput): TaskRow {
    assertNonEmptyString(input.prompt, 'prompt');
    const runner = parseRunner(input.runner);
    const preApproved = parsePreApproved(input.pre_approved);

    const mode = input.mode ?? 'single';
    if (!(TASK_MODES as readonly string[]).includes(mode)) {
      throw new BadRequestException(
        `Geçersiz mode: ${mode} (izinli: ${TASK_MODES.join(', ')})`,
      );
    }

    // Amadeus#27 6c-2: reject an unknown target up front, the same
    // "geçersiz: böyle bir X yok" pattern project_id/continue_of_task_id
    // already use below - a typo'd environment id must not sit pending
    // forever with no visible reason (spec: "yanlış tamamlanma iddiası yok"
    // extends to "sessizce hiç tamamlanmama" too).
    if (input.target_environment_id !== undefined) {
      assertNonEmptyString(input.target_environment_id, 'target_environment_id');
      const environment = this.db
        .select()
        .from(environments)
        .where(eq(environments.id, input.target_environment_id))
        .get();
      if (!environment) {
        throw new BadRequestException(
          `target_environment_id geçersiz: ${input.target_environment_id} böyle bir ortam yok`,
        );
      }
    }

    if (mode === 'single') {
      if (input.target_agent_id) {
        throw new BadRequestException(
          'target_agent_id sadece mode=loop görevlerinde kullanılır',
        );
      }
      if (input.agent_id !== undefined) {
        assertNonEmptyString(input.agent_id, 'agent_id');
      }
      if (input.verification_profile !== undefined) {
        assertNonEmptyString(
          input.verification_profile,
          'verification_profile',
        );
      }
      const now = new Date();
      const row = this.db
        .insert(tasks)
        .values({
          prompt: input.prompt,
          requested_agent_id: input.agent_id ?? null,
          verification_profile: input.verification_profile ?? null,
          status: 'pending',
          mode,
          runner,
          target_environment_id: input.target_environment_id ?? null,
          pre_approved: preApproved,
          session_id: randomUUID(),
          created_at: now,
          updated_at: now,
        })
        .returning()
        .get();
      this.recordTask(row.id, 'created');
      return withWarnings(row, preApprovalWarnings(preApproved));
    }

    // mode === 'loop' (Amadeus#8, Amadeus#21) - target_agent_id is whichever
    // agent this task is FOR; a room has no fixed roles, that agent invites
    // whoever else it needs itself (invite_agent).
    if (input.agent_id !== undefined) {
      throw new BadRequestException(
        'agent_id mode=single görevlerinde kullanılır - loop görevleri target_agent_id kullanır',
      );
    }
    if (input.verification_profile !== undefined) {
      throw new BadRequestException(
        'verification_profile yalnız mode=single görevlerinde kullanılır',
      );
    }
    assertNonEmptyString(input.target_agent_id, 'target_agent_id');
    const targetAgentId = input.target_agent_id as string;
    const targetAgent = this.db
      .select({ disabled: agents.disabled })
      .from(agents)
      .where(eq(agents.id, targetAgentId))
      .get();
    if (!targetAgent) {
      throw new BadRequestException(
        `target_agent_id geçersiz: ${input.target_agent_id} bulunamadı`,
      );
    }
    if (targetAgent.disabled) {
      throw new BadRequestException(
        `target_agent_id devre dışı: ${input.target_agent_id}`,
      );
    }

    const hasProject = input.project_id !== undefined;
    const hasContinuation = input.continue_of_task_id !== undefined;
    if (hasProject === hasContinuation) {
      throw new BadRequestException(
        'loop görevleri tam olarak birini gerektirir: project_id (yeni worktree) ya da continue_of_task_id (var olan bir göreve devam)',
      );
    }

    if (hasProject) {
      const project = this.db
        .select()
        .from(projects)
        .where(eq(projects.id, input.project_id as number))
        .get();
      if (!project) {
        throw new BadRequestException(
          `project_id geçersiz: ${input.project_id} böyle bir proje yok`,
        );
      }
    }

    if (hasContinuation) {
      const continuedFrom = this.get(input.continue_of_task_id as number); // 404 if missing
      if (!continuedFrom.worktree_path) {
        throw new BadRequestException(
          `continue_of_task_id geçersiz: görev ${input.continue_of_task_id} hiç worktree açmamış (mode=loop değil ya da henüz çalışmadı)`,
        );
      }
    }

    const now = new Date();
    const row = this.db
      .insert(tasks)
      .values({
        prompt: input.prompt,
        status: 'pending',
        mode,
        runner,
        target_environment_id: input.target_environment_id ?? null,
        pre_approved: preApproved,
        project_id: input.project_id ?? null,
        target_agent_id: input.target_agent_id,
        continue_of_task_id: input.continue_of_task_id ?? null,
        session_id: randomUUID(),
        created_at: now,
        updated_at: now,
      })
      .returning()
      .get();
    this.recordTask(row.id, 'created');
    return withWarnings(row, preApprovalWarnings(preApproved));
  }

  claim(
    input: ClaimTaskInput,
    now = new Date(),
    identity?: RequestIdentity,
  ): (TaskRow & Partial<TaskClaimContext>) | undefined {
    assertNonEmptyString(input?.runner_id, 'runner_id');
    assertNonEmptyString(input?.runner_label, 'runner_label');
    const runner = parseRunner(input?.runner);

    // An expired lease is not proof that the old runner died - and it is not
    // proof that the work did not happen either. Its executor may have
    // finished the task and lost only the report, so handing the same task to
    // a second runner would repeat every side effect the first one already
    // produced: files written, commits made, calls sent. QA-1 keeps the safe
    // half of that trade: the row is closed as an explicit indeterminate
    // failure and never re-dispatched on its own. Re-queueing an abandoned
    // task stays a deliberate act (create it again), and the original runner
    // can still deliver its stored outcome later - the owner check in patch()
    // lets its late report through and corrects this row.
    const abandoned = this.db
      .update(tasks)
      .set({
        status: 'error',
        error_message: INDETERMINATE_LEASE_MESSAGE,
        completed_at: now,
        lease_expires_at: null,
        updated_at: now,
      })
      .where(and(eq(tasks.status, 'running'), lte(tasks.lease_expires_at, now)))
      .returning()
      .all();
    for (const task of abandoned) {
      this.rules?.emitTaskEvent('task.failed', task);
      this.recordTask(task.id, 'updated');
    }

    const runnerMatches = or(eq(tasks.runner, runner), eq(tasks.runner, 'any'));
    // Amadeus#27 6c-2: an untargeted task (target_environment_id null) is
    // claimable by anyone matching `runner`, same as always. A targeted one
    // is claimable ONLY by the environment it names - a runner that never
    // reported its own environment_id (older gateway, or one running
    // without -center-url) fails closed on those, not open: it can still
    // claim untargeted work, just never one addressed to a specific machine
    // it cannot prove it is.
    const environmentMatches = input.environment_id
      ? or(
          isNull(tasks.target_environment_id),
          eq(tasks.target_environment_id, input.environment_id),
        )
      : isNull(tasks.target_environment_id);
    const claimable = and(
      runnerMatches,
      environmentMatches,
      eq(tasks.status, 'pending'),
    );
    const candidateId = sql<number>`(
      select ${tasks.id} from ${tasks}
      where ${claimable}
      order by ${tasks.created_at}, ${tasks.id}
      limit 1
    )`;
    const leaseExpiresAt = new Date(now.getTime() + TASK_LEASE_MS);

    // Candidate selection and the still-claimable check are one UPDATE.
    // UPDATE ... RETURNING yielding no row means another runner won; there
    // is never a select/update gap in which both runners can own the task.
    const claimed = this.db
      .update(tasks)
      .set({
        status: 'running',
        runner_id: input.runner_id,
        runner_label: input.runner_label,
        runner_identity: identity ? runnerIdentityKey(identity) : null,
        claimed_at: now,
        lease_expires_at: leaseExpiresAt,
        attempts: sql`${tasks.attempts} + 1`,
        updated_at: now,
      })
      .where(and(claimable, eq(tasks.id, candidateId)))
      .returning()
      .get();
    if (!claimed) return undefined;
    this.recordTask(claimed.id, 'updated');
    return { ...claimed, ...this.rules?.claimContext(claimed.id) };
  }

  heartbeat(id: number, input: HeartbeatTaskInput, now = new Date()): TaskRow {
    const previous = this.get(id);
    assertNonEmptyString(input?.runner_id, 'runner_id');
    const updated = this.db
      .update(tasks)
      .set({
        lease_expires_at: new Date(now.getTime() + TASK_LEASE_MS),
        updated_at: now,
      })
      .where(
        and(
          eq(tasks.id, id),
          eq(tasks.status, 'running'),
          eq(tasks.runner_id, input.runner_id),
        ),
      )
      .returning()
      .get();
    if (!updated) {
      throw new ConflictException(
        `Görev ${previous.id} bu yürütücüye ait değil veya artık çalışmıyor`,
      );
    }
    return updated;
  }

  // H7.3e-3a: a running automation's one-line notice. Unlike its result, it
  // does not wait for the review.
  deliver(
    id: number,
    input: unknown,
    identity: RequestIdentity | undefined,
    now = new Date(),
  ): RoutineNoticeReceipt {
    assertRunnerCredential(identity);
    this.get(id); // 404 if missing
    const notice = parseRoutineNotice(input);
    if (!this.rules) throw new Error('RulesService yok');
    const runner = {
      id: (input as { runner_id?: unknown }).runner_id,
      identity: runnerIdentityKey(identity),
    };
    return this.rules.recordNotice(id, runner, notice, now);
  }

  cancel(id: number): TaskRow {
    const previous = this.get(id);
    if (previous.error_message === TASK_CANCELLED) return previous;
    if (previous.status !== 'pending') {
      throw new ConflictException(
        'Yalnız kuyruktaki görevler doğrudan iptal edilebilir',
      );
    }

    const now = new Date();
    const updated = this.db
      .update(tasks)
      .set({
        status: 'error',
        error_message: TASK_CANCELLED,
        completed_at: now,
        lease_expires_at: null,
        updated_at: now,
      })
      .where(and(eq(tasks.id, id), eq(tasks.status, 'pending')))
      .returning()
      .get();
    if (!updated)
      throw new ConflictException('Görev çalışmaya başladı; yeniden yükleyin');
    this.recordTask(updated.id, 'updated');
    return updated;
  }

  patch(id: number, input: PatchTaskInput): TaskRow {
    const previous = this.get(id); // 404 if missing

    // A retried delivery must not erase a review decision or reset its clock.
    if (previous.error_message?.startsWith('verification_')) {
      if (
        input.status === 'done' &&
        (input.output ?? null) === previous.output &&
        (input.runner_id ?? null) === previous.runner_id
      )
        return previous;
      throw new ConflictException(
        'Sonuç inceleme aşamasında; yürütücü değiştiremez',
      );
    }

    // pending -> running is ownership acquisition, not a status report. It
    // must only happen through POST /tasks/claim's conditional update.
    if (previous.status === 'pending' && input.status === 'running') {
      throw new ConflictException(
        'pending bir görev yalnız POST /tasks/claim ile running olabilir',
      );
    }
    if (previous.runner_id && input.runner_id !== previous.runner_id) {
      throw new ConflictException(
        `Görev ${id} başka bir yürütücü tarafından sahiplenildi`,
      );
    }

    if (
      input.status !== undefined &&
      !(TASK_STATUSES as readonly string[]).includes(input.status)
    ) {
      throw new BadRequestException(
        `Geçersiz status: ${input.status} (izinli: ${TASK_STATUSES.join(', ')})`,
      );
    }

    const patch: Partial<typeof tasks.$inferInsert> = {
      updated_at: new Date(),
    };
    if (input.status !== undefined) patch.status = input.status;
    if (input.assigned_agent_id !== undefined) {
      patch.assigned_agent_id = input.assigned_agent_id;
    }
    if (input.account_id !== undefined) patch.account_id = input.account_id;
    if (input.output !== undefined) patch.output = input.output;
    if (input.error_message !== undefined) {
      patch.error_message = input.error_message;
    }
    if (input.worktree_path !== undefined) {
      patch.worktree_path = input.worktree_path;
    }
    if (input.branch_name !== undefined) patch.branch_name = input.branch_name;
    if (input.start_commit_sha !== undefined) {
      patch.start_commit_sha = input.start_commit_sha;
    }
    if (input.status === 'done') {
      patch.status = 'paused';
      patch.error_message = REVIEW_PENDING;
      patch.completed_at = null;
    }
    if (input.status === 'error') {
      patch.completed_at = new Date();
    }
    if (input.status !== undefined && input.status !== 'running') {
      patch.lease_expires_at = null;
    }

    const ownerCondition = previous.runner_id
      ? and(eq(tasks.id, id), eq(tasks.runner_id, previous.runner_id))
      : eq(tasks.id, id);
    const updated = this.db
      .update(tasks)
      .set(patch)
      .where(ownerCondition)
      .returning()
      .get();
    if (!updated) {
      throw new ConflictException(`Görev ${id} sahipliği değişti`);
    }

    if (previous.status !== updated.status && updated.status === 'done') {
      this.rules?.emitTaskEvent('task.finished', updated);
    }
    if (previous.status !== updated.status && updated.status === 'error') {
      this.rules?.emitTaskEvent('task.failed', updated);
    }
    this.recordTask(updated.id, 'updated');
    return updated;
  }

  review(id: number, input: ReviewTaskInput): TaskRow {
    if (typeof input?.accepted !== 'boolean')
      throw new BadRequestException('accepted gerekli');
    assertNonEmptyString(input.evidence, 'evidence');
    const previous = this.get(id);
    if (
      previous.status !== 'paused' ||
      previous.error_message !== REVIEW_PENDING ||
      previous.updated_at.toISOString() !== input.expected_updated_at
    ) {
      throw new ConflictException(
        'Sonuç değişti veya zaten incelendi; yeniden yükleyin',
      );
    }
    const updated = this.db
      .update(tasks)
      .set({
        status: input.accepted ? 'done' : 'error',
        error_message: `${input.accepted ? VERIFICATION_ACCEPTED : VERIFICATION_REJECTED} ${input.evidence.trim()}`,
        completed_at: new Date(),
        updated_at: new Date(),
      })
      .where(
        and(
          eq(tasks.id, id),
          eq(tasks.status, 'paused'),
          eq(tasks.error_message, REVIEW_PENDING),
          eq(tasks.updated_at, previous.updated_at),
        ),
      )
      .returning()
      .get();
    if (!updated)
      throw new ConflictException('Sonuç başka bir incelemede değişti');
    this.rules?.emitTaskEvent(
      input.accepted ? 'task.finished' : 'task.failed',
      updated,
    );
    if (input.accepted) {
      this.rules?.completeRoutineDelivery(updated);
      void this.rules?.deliverConnectorMessages(updated);
    }
    this.recordTask(updated.id, 'updated');
    return updated;
  }

  async reviewAndCleanup(id: number, input: ReviewTaskInput): Promise<TaskRow> {
    return this.cleanupVerificationWorktree(this.review(id, input));
  }

  async retryVerificationWorktreeCleanup(id: number): Promise<TaskRow> {
    const task = this.get(id);
    if (
      !task.verification_profile ||
      !task.worktree_path ||
      !['done', 'error'].includes(task.status)
    ) {
      throw new ConflictException(
        'Yalnız incelenmiş doğrulama worktree’si temizlenebilir',
      );
    }
    return this.cleanupVerificationWorktree(task);
  }

  private async cleanupVerificationWorktree(task: TaskRow): Promise<TaskRow> {
    if (
      !task.verification_profile ||
      !task.worktree_path ||
      task.verification_worktree_cleaned_at
    ) {
      return task;
    }
    let cleanupError: string | null = null;
    try {
      const response = await fetch(
        `${gatewayUrl()}/v1/task-verification-worktrees/${task.id}`,
        { method: 'DELETE', headers: gatewayAuthHeaders() },
      );
      if (!response.ok) {
        cleanupError = `Gateway temizliği HTTP ${response.status} döndürdü`;
      }
    } catch (error) {
      cleanupError = `Gateway temizliğine ulaşılamadı: ${error instanceof Error ? error.message : String(error)}`;
    }
    const now = new Date();
    const cleaned = this.db
      .update(tasks)
      .set({
        verification_worktree_cleaned_at: cleanupError ? null : now,
        verification_worktree_cleanup_error:
          cleanupError?.slice(0, 500) ?? null,
        updated_at: now,
      })
      .where(eq(tasks.id, task.id))
      .returning()
      .get()!;
    this.recordTask(cleaned.id, 'updated');
    return cleaned;
  }
}
