import {
  sqliteTable,
  integer,
  text,
  real,
  blob,
  primaryKey,
  index,
  uniqueIndex,
} from 'drizzle-orm/sqlite-core';

// Field names match the wire contract (Project type in the frontend, and
// the old projects.json shape) rather than TS camelCase convention - same
// choice already made for StoredToken/Proposal in github-auth and memory.
// One less mapping layer between DB row and API response.
export const projects = sqliteTable('projects', {
  id: integer('id').primaryKey({ autoIncrement: true }),
  name: text('name').notNull(),
  repo_path: text('repo_path').notNull(),
  vault_note: text('vault_note').notNull(),
  // Amadeus#27 6d-1: a project MAY also carry a GitHub source, so an
  // environment that has never seen repo_path locally (VPS, a "başka
  // bağlı bilgisayar") can clone it instead of failing outright (6d-2).
  // Both nullable - a local-only project (today's only kind, repo_path
  // already a real clone on the owner's own PC) stays valid with neither set;
  // repo_path keeps meaning "the last known/expected local clone path",
  // not replaced by github_url.
  github_url: text('github_url'),
  default_branch: text('default_branch'),
});

export type ProjectRow = typeof projects.$inferSelect;
export type NewProjectRow = typeof projects.$inferInsert;

// Chat workspaces are independent from the repository-backed `projects` table.
export const CHAT_PROJECT_ICONS = [
  'folder', 'code', 'pen', 'book', 'chart', 'star', 'heart', 'globe', 'flask', 'briefcase',
] as const;
export type ChatProjectIcon = (typeof CHAT_PROJECT_ICONS)[number];

export const CHAT_PROJECT_COLORS = [
  'gray', 'red', 'orange', 'yellow', 'green', 'blue', 'purple', 'pink',
] as const;
export type ChatProjectColor = (typeof CHAT_PROJECT_COLORS)[number];

export const chatProjects = sqliteTable('chat_projects', {
  id: integer('id').primaryKey({ autoIncrement: true }),
  name: text('name').notNull(),
  icon: text('icon').notNull(),
  color: text('color').notNull(),
  instructions: text('instructions').notNull().default(''),
  repo_id: integer('repo_id'), // optional link to one existing repository-backed project
  created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
  updated_at: integer('updated_at', { mode: 'timestamp' }).notNull(),
}, (t) => [uniqueIndex('chat_projects_repo_id_unique').on(t.repo_id)]);

export type ChatProjectRow = typeof chatProjects.$inferSelect;
export type NewChatProjectRow = typeof chatProjects.$inferInsert;

export const PROJECT_SOURCE_KINDS = ['file', 'text', 'url', 'vault'] as const;
export type ProjectSourceKind = (typeof PROJECT_SOURCE_KINDS)[number];

export const PROJECT_SOURCE_STATUSES = ['pending', 'ready', 'error'] as const;
export type ProjectSourceStatus = (typeof PROJECT_SOURCE_STATUSES)[number];

export const PROJECT_SOURCE_SUMMARY_STATUSES = ['pending', 'ready', 'failed'] as const;
export type ProjectSourceSummaryStatus = (typeof PROJECT_SOURCE_SUMMARY_STATUSES)[number];

export const projectSources = sqliteTable('project_sources', {
  id: integer('id').primaryKey({ autoIncrement: true }),
  project_id: integer('project_id').notNull().references(() => chatProjects.id),
  kind: text('kind', { enum: PROJECT_SOURCE_KINDS }).notNull(),
  title: text('title').notNull(),
  mime: text('mime'),
  size_bytes: integer('size_bytes').notNull(),
  status: text('status', { enum: PROJECT_SOURCE_STATUSES }).notNull(),
  summary_status: text('summary_status', { enum: PROJECT_SOURCE_SUMMARY_STATUSES }).notNull().default('pending'),
  error: text('error'),
  summary: text('summary').notNull().default(''),
  content: text('content').notNull().default(''),
  content_version: integer('content_version').notNull().default(1),
  file_path: text('file_path'),
  url: text('url'),
  vault_ref: text('vault_ref'),
  ref_kind: text('ref_kind', { enum: ['note', 'folder'] }),
  ref_count: integer('ref_count'),
  created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
  updated_at: integer('updated_at', { mode: 'timestamp' }).notNull(),
}, (t) => [index('project_sources_project_id_idx').on(t.project_id)]);

export type ProjectSourceRow = typeof projectSources.$inferSelect;
export type NewProjectSourceRow = typeof projectSources.$inferInsert;

export const projectSourceChunks = sqliteTable('project_source_chunks', {
  id: integer('id').primaryKey({ autoIncrement: true }),
  source_id: integer('source_id').notNull(),
  seq: integer('seq').notNull(),
  text: text('text').notNull(),
  search_text: text('search_text').notNull(),
}, (t) => [
  uniqueIndex('project_source_chunks_source_seq_unique').on(t.source_id, t.seq),
  index('project_source_chunks_source_id_idx').on(t.source_id, t.id),
]);

export type ProjectSourceChunkRow = typeof projectSourceChunks.$inferSelect;
export type NewProjectSourceChunkRow = typeof projectSourceChunks.$inferInsert;

export const projectSourceChunkEmbeddings = sqliteTable('project_source_chunk_embeddings', {
  chunk_id: integer('chunk_id').notNull().references(() => projectSourceChunks.id, { onDelete: 'cascade' }),
  model_key: text('model_key').notNull(),
  dim: integer('dim').notNull(),
  vector: blob('vector', { mode: 'buffer' }).notNull(),
  created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
}, (t) => [
  primaryKey({ columns: [t.chunk_id, t.model_key] }),
  index('project_source_embeddings_model_chunk_idx').on(t.model_key, t.chunk_id),
]);

// Faz 8 / Dilim E2: internet-facing clients get individually revocable
// credentials. token_hash is the only credential material persisted; the
// plaintext token is returned once, when an enrollment is consumed.
export const devices = sqliteTable('devices', {
  id: text('id').primaryKey(),
  name: text('name').notNull(),
  platform: text('platform').notNull(), // ios|android|desktop|cli|other
  token_hash: text('token_hash').notNull(),
  created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
  last_seen_at: integer('last_seen_at', { mode: 'timestamp' }),
  revoked_at: integer('revoked_at', { mode: 'timestamp' }),
  // PUSH-2: where a phone can be woken (APNs device token). Written only by
  // the device itself (PUT /devices/self/push-token), never listed or
  // returned; revoke clears it. Not unique on purpose: a reinstalled app on
  // a re-paired phone brings the same APNs token to a new row, and writing
  // it must never touch another row. The sender sends once per token.
  push_token: text('push_token'),
  push_provider: text('push_provider'), // apns
  push_environment: text('push_environment'), // sandbox|production
  push_updated_at: integer('push_updated_at', { mode: 'timestamp' }),
});

export type DeviceRow = typeof devices.$inferSelect;
export type NewDeviceRow = typeof devices.$inferInsert;

// The phone link (src/phone-link): this computer's place on the owner's server
// and the phones that may reach it over there. One row; the token is this
// computer's device token ON THE SERVER, kept readable because it is sent.
export const phoneLink = sqliteTable('phone_link', {
  id: integer('id').primaryKey(), // always 1
  server_url: text('server_url').notNull(),
  host_id: text('host_id').notNull(), // this computer's device id on the server
  server_token: text('server_token').notNull(),
  created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
});

// One key per phone. device_id is the phone's row in devices HERE; revoking it
// there closes the link too.
export const phoneLinkPeers = sqliteTable('phone_link_peers', {
  id: text('id').primaryKey(),
  device_id: text('device_id').notNull(),
  psk: text('psk').notNull(), // 32 bytes, base64url
  created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
});

export const deviceEnrollments = sqliteTable('device_enrollments', {
  code: text('code').primaryKey(),
  expires_at: integer('expires_at', { mode: 'timestamp' }).notNull(),
  used_at: integer('used_at', { mode: 'timestamp' }),
  created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
  failed_attempts: integer('failed_attempts').notNull().default(0),
});

export type DeviceEnrollmentRow = typeof deviceEnrollments.$inferSelect;
export type NewDeviceEnrollmentRow = typeof deviceEnrollments.$inferInsert;

// M5-5a: routines select an explicit subset of the fixed agent's existing
// permissions. MCP skills represent connected services; memory scopes are
// the agent's already-granted read boundaries. Delivery is modeled now but
// executed later in 5h. These values are also copied to a generated task so
// one run keeps the exact selection it started with if the rule is edited.
export type RoutineSource =
  | { type: 'skill'; skill_id: string }
  | { type: 'memory'; scope: string }
  | { type: 'open_work' };

// H7.2d: origin_chat writes the accepted result into the saved chat that made
// the rule (an agent's rule only; the backend writes it, never the client).
export type RoutineDeliveryTarget =
  | { type: 'agent_chat' }
  | { type: 'origin_chat'; chat_session_id: number }
  | { type: 'connector'; skill_id: string; destination: string };

// Amadeus#7: a task submitted (mobile/curl for now) that lands here until
// the PC's Electron poller picks it up. requested_agent_id is what the
// caller asked for, if anything; assigned_agent_id is what actually ran
// (same value, or the poller's auto-assign classification result).
//
// Amadeus#8 adds a second mode alongside that single-shot path: mode='loop'
// dispatches into a multi-agent room (gateway's POST /v1/rooms, Amadeus#21
// R5b - originally a fixed CEO->coder->QA orchestrator, POST /v1/orchestrate,
// removed) instead of one POST /v1/route call. target_agent_id (Amadeus#21's
// own schema migration, replacing the old fixed-role ceo_agent_id/
// coder_agent_id/qa_agent_id trio) is simply whichever agent the loop task
// is FOR - a room has no fixed roles, that agent invites whoever else it
// needs itself via its own invite_agent tool call. Either project_id (a
// fresh worktree, cloned from that project's repo_path) or
// continue_of_task_id (reuse an earlier loop task's worktree_path) selects
// the room's work_dir. worktree_path is filled in once the gateway creates
// or resolves the worktree, so a later task's continue_of_task_id has
// something to point at. The room model has no "paused" status (account
// exhaustion is reported as a plain "error" - a room's turn either finishes
// or errors, there is no job-level waiting state the way the old
// orchestrator had).
export const tasks = sqliteTable(
  'tasks',
  {
    id: integer('id').primaryKey({ autoIncrement: true }),
    prompt: text('prompt').notNull(),
    requested_agent_id: text('requested_agent_id'),
    verification_profile: text('verification_profile'),
    assigned_agent_id: text('assigned_agent_id'),
    status: text('status').notNull().default('pending'), // pending|running|paused|done|error
    account_id: text('account_id'),
    // A requested provider account is distinct from account_id, which records
    // the account that actually completed a single-route task.
    target_brand: text('target_brand'),
    model: text('model'),
    requested_account_id: text('requested_account_id'),
    effort: text('effort'),
    fast: integer('fast', { mode: 'boolean' }),
    output: text('output'),
    error_message: text('error_message'),
    session_id: text('session_id').notNull(),
    created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
    updated_at: integer('updated_at', { mode: 'timestamp' }).notNull(),
    completed_at: integer('completed_at', { mode: 'timestamp' }),
    mode: text('mode').notNull().default('single'), // single|loop
    project_id: integer('project_id'),
    target_agent_id: text('target_agent_id'),
    worktree_path: text('worktree_path'),
    verification_worktree_cleaned_at: integer(
      'verification_worktree_cleaned_at',
      { mode: 'timestamp' },
    ),
    verification_worktree_cleanup_error: text(
      'verification_worktree_cleanup_error',
    ),
    continue_of_task_id: integer('continue_of_task_id'),
    runner: text('runner').notNull().default('desktop'), // desktop|server|any
    // Amadeus#27 6c-2: which SPECIFIC registered environment must run this,
    // distinct from `runner`'s coarse desktop/server/any category - two PCs
    // both register as runner='desktop', so `runner` alone cannot say "the
    // OTHER PC, not this one" (spec's third choice, "başka bağlı bilgisayar").
    // Null keeps today's behaviour untouched (any runner matching `runner`
    // may claim it) - this is additive, not a replacement for `runner`.
    // No hard FK to environments.id, same as every other cross-reference in
    // this table (project_id, continue_of_task_id) - validated in the
    // service layer instead (TasksService.create).
    target_environment_id: text('target_environment_id'),
    pre_approved: text('pre_approved', { mode: 'json' })
      .$type<string[]>()
      .notNull()
      .default([]),
    routine_sources: text('routine_sources', { mode: 'json' })
      .$type<RoutineSource[]>()
      .notNull()
      .default([]),
    routine_delivery_targets: text('routine_delivery_targets', { mode: 'json' })
      .$type<RoutineDeliveryTarget[]>()
      .notNull()
      .default([]),
    runner_id: text('runner_id'),
    runner_label: text('runner_label'),
    // Who claimed it, as the guard authenticated them ("device:<id>",
    // "legacy:legacy"), where runner_id is only what the caller said. Null for
    // a task claimed before migration 0057.
    runner_identity: text('runner_identity'),
    claimed_at: integer('claimed_at', { mode: 'timestamp' }),
    lease_expires_at: integer('lease_expires_at', { mode: 'timestamp' }),
    attempts: integer('attempts').notNull().default(0),
    // Amadeus#27 6e-1: which branch/commit this task's own worktree
    // actually started from - set once, alongside worktree_path, when a
    // loop task's gateway (internal/taskrunner/loop.go) first dispatches
    // it. Both null for a single-mode task (no worktree at all) and for a
    // continuation (the ORIGINAL task in the chain already recorded them -
    // see PatchTaskInput's doc comment on why a continuation must not
    // overwrite these with a second room's identity).
    branch_name: text('branch_name'),
    start_commit_sha: text('start_commit_sha'),
  },
  (table) => [
    index('tasks_claim_idx').on(
      table.status,
      table.runner,
      table.target_environment_id,
      table.created_at,
      table.id,
    ),
  ],
);

export type TaskRow = typeof tasks.$inferSelect;
export type NewTaskRow = typeof tasks.$inferInsert;

// Faz 8 / Dilim E1: rules translate schedule or named events into the same
// task rows the Electron poller already consumes. trigger_config and detail
// stay JSON on the wire; Drizzle handles the SQLite text serialization.
export const rules = sqliteTable(
  'rules',
  {
    id: integer('id').primaryKey({ autoIncrement: true }),
    name: text('name').notNull(),
    enabled: integer('enabled', { mode: 'boolean' }).notNull().default(true),
    trigger_kind: text('trigger_kind').notNull(), // schedule|event|status
    trigger_config: text('trigger_config', { mode: 'json' })
      .$type<Record<string, unknown>>()
      .notNull(),
    prompt: text('prompt').notNull(),
    requested_agent_id: text('requested_agent_id'),
    mode: text('mode').notNull().default('single'), // single|loop
    project_id: integer('project_id'),
    target_agent_id: text('target_agent_id'),
    // Kullanıcı isteğiyle (2026-09-10): loop bir persona'ya pinlenmeden de
    // kurulabilsin - target_agent_id yerine bu doluysa, her ateşlemede o
    // markadan gerçek, o an tanımlı bir agent taze seçiliyor (RulesService.
    // resolveBrandAgent - bkz. fire()'ın dokusu). Tam olarak ikisinden biri
    // doldurulur, ikisi birden değil.
    target_brand: text('target_brand'),
    target_model: text('target_model'),
    target_account_id: text('target_account_id'),
    target_effort: text('target_effort'),
    target_fast: integer('target_fast', { mode: 'boolean' }),
    runner: text('runner').notNull().default('desktop'), // desktop|server|any
    pre_approved: text('pre_approved', { mode: 'json' })
      .$type<string[]>()
      .notNull()
      .default([]),
    sources: text('sources', { mode: 'json' })
      .$type<RoutineSource[]>()
      .notNull()
      .default([]),
    delivery_targets: text('delivery_targets', { mode: 'json' })
      .$type<RoutineDeliveryTarget[]>()
      .notNull()
      .default([]),
    timezone: text('timezone').notNull(),
    created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
    updated_at: integer('updated_at', { mode: 'timestamp' }).notNull(),
    // Counts edits to what the user configured (PATCH, and the scheduler turning
    // a rule off). updated_at is second-resolution and also moves on every run,
    // so it cannot tell two edits in the same second apart; PATCH with
    // expected_revision is refused with 409 when this has moved.
    revision: integer('revision').notNull().default(0),
    // Who set the rule up (H7.2a): 'user' | 'agent'. NULL on rows from before
    // this column reads as 'user'. The two ids are the gateway's claim about
    // the chat and agent behind an agent's tool call; set at create only.
    created_via: text('created_via'),
    created_session_id: text('created_session_id'),
    created_agent_id: text('created_agent_id'),
    // H7.2b: when a repeating agent rule closes by itself (30 days after it was
    // set up, or after the user last turned it on). NULL: never.
    expires_at: integer('expires_at', { mode: 'timestamp' }),
    last_run_at: integer('last_run_at', { mode: 'timestamp' }),
    next_run_at: integer('next_run_at', { mode: 'timestamp' }),
    // Runtime cursor for status queries (5e). Not part of the trigger the
    // user edits; cleared when the trigger itself changes.
    status_state: text('status_state', { mode: 'json' }).$type<{
      condition_true: boolean;
      last_checked_at: string;
      last_fired_at: string | null;
      last_item_keys?: string[];
    } | null>(),
  },
  (table) => [
    index('rules_due_idx').on(table.enabled, table.next_run_at),
    index('rules_event_idx').on(table.trigger_kind),
  ],
);

export type RuleRow = typeof rules.$inferSelect;
export type NewRuleRow = typeof rules.$inferInsert;

export const ruleRuns = sqliteTable(
  'rule_runs',
  {
    id: integer('id').primaryKey({ autoIncrement: true }),
    rule_id: integer('rule_id').notNull(),
    fired_at: integer('fired_at', { mode: 'timestamp' }).notNull(),
    // schedule|event, or the authenticated device name for manual runs;
    // legacy and trusted internal local callers use legacy/manual respectively.
    origin: text('origin').notNull(),
    event_name: text('event_name'),
    task_id: integer('task_id'),
    outcome: text('outcome').notNull(), // created|skipped|error
    detail: text('detail', { mode: 'json' }).$type<Record<
      string,
      unknown
    > | null>(),
    // Persisted because phone retries can arrive after a process restart.
    // SQLite permits many NULLs in this unique index, while manual requests
    // with the same key for one rule can produce only one run and one task.
    idempotency_key: text('idempotency_key'),
  },
  (table) => [
    index('rule_runs_history_idx').on(table.rule_id, table.fired_at, table.id),
    uniqueIndex('rule_runs_idempotency_idx').on(
      table.rule_id,
      table.idempotency_key,
    ),
  ],
);

export type RuleRunRow = typeof ruleRuns.$inferSelect;
export type NewRuleRunRow = typeof ruleRuns.$inferInsert;

// H7.3e-3a: when each automation notice was accepted; the hourly limits count
// these rows. Kept apart from rule_runs and the chat because deleting the rule
// or the chat must not reset the limits. Rows older than a day are removed on
// write, so the table stays small enough to need no index. No owner column:
// rules have none, the whole centre belongs to one person.
export const routineNoticeLog = sqliteTable('routine_notice_log', {
  id: integer('id').primaryKey({ autoIncrement: true }),
  rule_id: integer('rule_id').notNull(),
  at: integer('at', { mode: 'timestamp_ms' }).notNull(),
});

// When each run of an agent's rule was started; the agents' shared hourly
// ceiling counts these rows. Kept apart from rule_runs because deleting a rule
// deletes its runs, and that must not give the agents new runs. Rows that left
// the window are removed on write.
export const agentRuleFireLog = sqliteTable('agent_rule_fire_log', {
  id: integer('id').primaryKey({ autoIncrement: true }),
  at: integer('at', { mode: 'timestamp_ms' }).notNull(),
});

// Device identity must remain attributable even when an operation deletes
// its target. This deliberately small audit table records privileged rule
// mutations without changing the public rule response contract.
export const ruleAuditLog = sqliteTable(
  'rule_audit_log',
  {
    id: integer('id').primaryKey({ autoIncrement: true }),
    action: text('action').notNull(), // create|update|delete|expire
    rule_id: integer('rule_id').notNull(),
    actor_kind: text('actor_kind').notNull(), // device|legacy|local|agent
    actor_id: text('actor_id').notNull(),
    actor_name: text('actor_name').notNull(),
    created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
  },
  (table) => [index('rule_audit_rule_idx').on(table.rule_id, table.created_at)],
);

export type RuleAuditLogRow = typeof ruleAuditLog.$inferSelect;
export type NewRuleAuditLogRow = typeof ruleAuditLog.$inferInsert;

// Amadeus#9: the dashboard's own copy of the agent roster - source of truth
// (unlike tasks/projects, the gateway's internal/agents.Table used to be the
// only place this lived, read-only, loaded once from agents.yaml). Every
// create/update/delete here is pushed live to the gateway's POST/PUT/DELETE
// /v1/agents (AgentsService), so the two stay in sync without a gateway
// restart. id is NOT autoincrement - it's the user-chosen slug ("hera",
// "sage") that both agents.yaml and internal/agents.Table already key on.
// extra_args is JSON-encoded (drizzle/sqlite has no native array column).
export const agents = sqliteTable('agents', {
  id: text('id').primaryKey(),
  name: text('name').notNull(),
  persona: text('persona').notNull(),
  task: text('task').notNull(),
  brand: text('brand').notNull(), // "claude" | "codex" | "ollama"
  // account_id (Amadeus#20, 2026-09-01): pins this agent to one specific
  // accounts.Table row (ör. Crook -> "ollama-qwen3-8b") - was agents.yaml-
  // only until now (internal/agents.Agent.AccountID), never round-tripped
  // through this table/the gateway's PUT, so any dashboard edit silently
  // dropped an existing pin. See allow_local_fallback below for the same
  // real bug on that one.
  account_id: text('account_id'),
  extra_args: text('extra_args'), // JSON-encoded string[] or null
  allow_local_fallback: integer('allow_local_fallback', { mode: 'boolean' })
    .notNull()
    .default(false),
  // Persisted (not just returned transiently on write) so GET /agents can
  // show a "senkron bekliyor" badge on rows whose last push to the gateway
  // failed, per the spec's Edge Cases section (Amadeus#9, issue #9).
  // Amadeus#20: which engine runs this agent's turns. Empty/null means
  // "derive from the serving account" - stored as a preference, never as a
  // resolved value, so the choice stays visible and editable.
  engine: text('engine'),
  approval_mode: text('approval_mode').notNull().default('ask'),
  // agent_type/filesystem_access/workspace_mode/delegation_*/memory_*/
  // secret_ids (agent screen redesign, 2026-09-11): mirrors
  // internal/agents.Agent's own new fields, same round-trip contract as
  // account_id/engine above - see AgentsService's toView/create/update for
  // why every write path must send all of them. None of these are read by
  // the gateway's tool loop yet (see agents.Agent's doc comments); they are
  // persisted preferences only, same as engine was before Amadeus#20.
  agent_type: text('agent_type'),
  filesystem_access: text('filesystem_access'),
  workspace_mode: text('workspace_mode'),
  delegation_enabled: integer('delegation_enabled', { mode: 'boolean' })
    .notNull()
    .default(false),
  delegation_allowed_agents: text('delegation_allowed_agents'), // JSON-encoded string[] or null
  memory_read_scopes: text('memory_read_scopes'), // JSON-encoded string[] or null
  memory_write_policy: text('memory_write_policy'),
  // H4.1c: the gateway keeps the shared memory layer (MEMORY.md, USER.md)
  // away from an isolated agent's sessions - enforced there, not a
  // preference. NOT NULL DEFAULT false: every existing agent is not isolated
  // (migration 0056). Sent to the gateway on every push (policyGatewayFields).
  memory_isolated: integer('memory_isolated', { mode: 'boolean' })
    .notNull()
    .default(false),
  secret_ids: text('secret_ids'), // JSON-encoded string[] or null - identifiers only, never values
  // disabled/model/delegation_max_depth/timeout_seconds/max_turns (agent
  // screen Pass 3, 2026-09-11): same round-trip contract as the block above.
  // disabled is the inverse of the UI's "Enabled" checkbox - stored this way
  // (not "enabled") so the zero value (false) means "active", matching every
  // agent written before this column existed (see internal/agents.Agent's
  // own doc comment on why - no migration/backfill needed). It's also the
  // only field in this whole block the gateway actually enforces
  // (router.resolveBrandAndArgs refuses a disabled agent), along with model
  // (becomes a real --model flag for claude/codex) - everything else here is
  // still a persisted preference only.
  disabled: integer('disabled', { mode: 'boolean' }).notNull().default(false),
  model: text('model'),
  delegation_max_depth: integer('delegation_max_depth'),
  timeout_seconds: integer('timeout_seconds'),
  max_turns: integer('max_turns'),
  gateway_synced: integer('gateway_synced', { mode: 'boolean' })
    .notNull()
    .default(false),
  created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
  updated_at: integer('updated_at', { mode: 'timestamp' }).notNull(),
});

export type AgentRow = typeof agents.$inferSelect;
export type NewAgentRow = typeof agents.$inferInsert;

// M12: an agent's avatar, kept in its own table so the agents list never
// loads image bytes (list/get read only agent_id + rev). image is the
// rendered square PNG clients display; source_system/source_json are the
// opaque avatar definition the desktop rendered it from - stored, never
// interpreted here, so the avatar system can change without a migration.
// rev is the first 16 hex chars of sha256(image). No FK (agent_skills has
// none either and foreign_keys is not enabled); AgentsService.remove()
// deletes the row explicitly.
export const agentAvatars = sqliteTable('agent_avatars', {
  agent_id: text('agent_id').primaryKey(),
  image: blob('image', { mode: 'buffer' }).notNull(),
  rev: text('rev').notNull(),
  source_system: text('source_system'),
  source_json: text('source_json'),
  updated_at: text('updated_at').notNull(), // ISO-8601
});

export type AgentAvatarRow = typeof agentAvatars.$inferSelect;

// Amadeus#16: the dashboard's own copy of the account pool - same
// file->DB-source-of-truth migration agents got in Amadeus#9. Every
// create/update/delete here is pushed live to the gateway's POST/PUT/DELETE
// /v1/accounts (AccountsService), so the two stay in sync without a gateway
// restart. id is NOT autoincrement - it's the user-chosen slug
// ("claude-1", "ollama-qwen3-8b") that both accounts.yaml and
// internal/accounts.Table already key on. config_env/config_path are set by
// the login flow (cloud brands) or left empty (local brands, Amadeus#14's
// existing optional-field convention) - never entered by hand in the UI.
export const accounts = sqliteTable('accounts', {
  id: text('id').primaryKey(),
  brand: text('brand').notNull(), // "claude" | "codex" | "ollama"
  config_env: text('config_env'),
  config_path: text('config_path'),
  command: text('command').notNull(),
  active: integer('active', { mode: 'boolean' }).notNull().default(true),
  model: text('model'),
  local: integer('local', { mode: 'boolean' }).notNull().default(false),
  // Amadeus#20 credential fields. auth decides whether this account can drive
  // the harness's own tool loop: "subscription-cli" (default) cannot, because
  // the provider only honors that credential when its own executable presents
  // it; "oauth-token" and "api-key" can. secret_ref is a FILE NAME under
  // .secrets/, never the secret - a dumped table leaks names, not keys.
  auth: text('auth').notNull().default('subscription-cli'),
  secret_ref: text('secret_ref'),
  base_url: text('base_url'),
  // Persisted (not just returned transiently on write) so GET /accounts can
  // show a "senkron bekliyor" badge on rows whose last push to the gateway
  // failed - same convention as agents.gateway_synced (Amadeus#9).
  gateway_synced: integer('gateway_synced', { mode: 'boolean' })
    .notNull()
    .default(false),
  created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
  updated_at: integer('updated_at', { mode: 'timestamp' }).notNull(),
});

export type AccountRow = typeof accounts.$inferSelect;
export type NewAccountRow = typeof accounts.$inferInsert;

// Amadeus#13: importable/authorable capability a skill grants an agent.
// type=prompt is a SKILL.md/plugin-format instruction bundle (claude
// --plugin-dir, codex plugin marketplace); type=mcp is a tool server
// (claude --mcp-config, codex --profile config.toml). source=github means
// repo_url+ref are set and content/connection were derived from a clone;
// source=authored means the user wrote content/connection directly via the
// dashboard form. content and connection are mutually exclusive by type,
// enforced in SkillsService, not at the schema level (sqlite has no CHECK
// across app-level union types worth the ceremony here).
export const skills = sqliteTable('skills', {
  id: text('id').primaryKey(),
  name: text('name').notNull(),
  description: text('description').notNull(),
  type: text('type').notNull(), // "prompt" | "mcp"
  source: text('source').notNull(), // "github" | "authored"
  repo_url: text('repo_url'),
  ref: text('ref'),
  // source_path: which file within repo_url this skill came from (e.g.
  // "skills/accessibility/SKILL.md") - a repo can bundle many skills
  // (Amadeus#13, found dogfooding 2026-08-23: a 288-skill monorepo), so
  // repo_url alone no longer identifies one skill. Null for source=authored
  // and for a whole-repo source=github import (a real .claude-plugin/
  // plugin.json structure, or an mcp signal with no single-file location).
  // Dashboard-backend-only bookkeeping (re-import dedup, UI display) - the
  // gateway never needs it, not part of skillPushBody.
  source_path: text('source_path'),
  tags: text('tags').notNull().default('[]'), // JSON-encoded string[]
  content: text('content'), // type=prompt: SKILL.md text
  connection: text('connection'), // type=mcp: JSON connection shape (see SkillsService)
  // OA-02 faz 3: type=mcp skill'ler için sürümlü server/tool erişim kuralları
  // (JSON, bkz. mcp-policy.ts McpPolicy şekli). Null/eski kayıt "her tool
  // unknown effect + prompt approval" demektir - burada otomatik bir allow
  // türetilmez. connection'ın aksine burada auth/secret değeri yok, bu yüzden
  // SkillSecretsService redaction/resolve akışından geçmez.
  mcp_policy: text('mcp_policy'),
  gateway_synced: integer('gateway_synced', { mode: 'boolean' })
    .notNull()
    .default(false),
  // AC7 (Amadeus#13 spec): a skill whose gateway-local materialization or
  // codex plugin removal failed on delete is NOT hard-deleted - it's marked
  // here and stays visible on the Skills page instead of silently vanishing
  // while its on-disk/codex-side state is still dangling.
  cleanup_failed: integer('cleanup_failed', { mode: 'boolean' })
    .notNull()
    .default(false),
  // Kullanıcı isteği (2026-08-27): bir skill'i silmeden geçici olarak devre
  // dışı bırakma. agent_skills'teki atama AYNEN kalır - active=false sadece
  // AgentsService.getSkillIDs'in gateway'e PUSH ederken bu skill_id'yi
  // filtrelemesini sağlıyor (Amadeus#13's skillArgs/provisionCodexSkills
  // hiç görmüyor), yani gateway tarafında hiçbir değişiklik gerekmedi -
  // devre dışı bir skill agent'ın CLI çağrısına hiç karışmıyor ama
  // atama/geçmiş kaybolmuyor, tek tık ile tekrar aktif edilebiliyor.
  active: integer('active', { mode: 'boolean' }).notNull().default(true),
  // type=mcp: the person's own chats with no bot chosen may use it too.
  botless: integer('botless', { mode: 'boolean' }).notNull().default(false),
  // H8.2-1: set when the skill came from an installed plugin.
  plugin_id: text('plugin_id'),
  // H8.2-3: a plugin connection whose definition changed in an update stays as
  // it was, off, until the user approves the new definition. Nothing but that
  // approval may turn it on.
  needs_reapproval: integer('needs_reapproval', { mode: 'boolean' }).notNull().default(false),
  created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
  updated_at: integer('updated_at', { mode: 'timestamp' }).notNull(),
});

export type SkillRow = typeof skills.$inferSelect;
export type NewSkillRow = typeof skills.$inferInsert;

// H8.2-1: one installed plugin package. Only its skill and command text is
// installed (as skills rows); the stored files are a record, never run.
export const plugins = sqliteTable('plugins', {
  id: text('id').primaryKey(),
  name: text('name').notNull(),
  description: text('description').notNull(),
  version: text('version'),
  source_url: text('source_url').notNull(), // https URL or absolute folder path
  source_subdir: text('source_subdir'),
  commit_sha: text('commit_sha'), // null for a folder source
  // H8.2-3: branch / tag / sha given at install; null = the default branch.
  source_ref: text('source_ref'),
  // H8.2-5a: the list entry this plugin was installed from (null = installed
  // from an address), and the paths a "strict: false" entry names (JSON array;
  // null = everything the package has).
  marketplace_plugin: text('marketplace_plugin'),
  selection: text('selection'),
  content_digest: text('content_digest').notNull(),
  inventory: text('inventory').notNull(), // JSON of the inspection summary (masked)
  trust: text('trust').notNull(), // "talimat" | "program" | "desteklenmeyen"
  active: integer('active', { mode: 'boolean' }).notNull().default(true),
  created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
});

export type PluginRow = typeof plugins.$inferSelect;

// H8.2-5a: a plugin list the person added. Only a cleaned snapshot of its
// marketplace.json is kept; nothing in it is installed or trusted.
export const pluginMarketplaces = sqliteTable('plugin_marketplaces', {
  id: text('id').primaryKey(),
  name: text('name').notNull(),
  source_url: text('source_url').notNull(), // https URL or absolute folder path
  source_ref: text('source_ref'),
  source_subdir: text('source_subdir'),
  commit_sha: text('commit_sha'), // null for a folder source
  entries: text('entries').notNull(), // JSON: { items, omitted, invalid }
  created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
  refreshed_at: integer('refreshed_at', { mode: 'timestamp' }).notNull(),
});

export type PluginMarketplaceRow = typeof pluginMarketplaces.$inferSelect;

// Amadeus#13: which agents have which skills assigned. Junction only - no
// extra columns, assignment itself carries no per-pair state (the actual
// "is this installed" bookkeeping for codex-brand prompt skills lives in
// account_skill_installs below, keyed by account not agent, since multiple
// agents can share one codex account).
export const agentSkills = sqliteTable(
  'agent_skills',
  {
    agent_id: text('agent_id').notNull(),
    skill_id: text('skill_id').notNull(),
  },
  (t) => [primaryKey({ columns: [t.agent_id, t.skill_id] })],
);

export type AgentSkillRow = typeof agentSkills.$inferSelect;
export type NewAgentSkillRow = typeof agentSkills.$inferInsert;

// Amadeus#13: reference-counted codex plugin installs, one row per
// (account, skill). account_id is an accounts.yaml id (e.g. "codex-1"), not
// an agent id - accounts.Pool can route several agents through the same
// codex account, so "how many assigned agents currently need this skill on
// this account" is what ref_count tracks. plugin_id is the id
// `codex plugin list --json` resolved the marketplace down to (see spec's
// "Codex plugin akışı" section) - remove uses this, not a guess. Only
// populated for type=prompt skills on codex-brand accounts; type=mcp skills
// never touch this table (they're per-agent isolated via --profile, no
// shared/global install to count references on).
export const accountSkillInstalls = sqliteTable(
  'account_skill_installs',
  {
    account_id: text('account_id').notNull(),
    skill_id: text('skill_id').notNull(),
    plugin_id: text('plugin_id').notNull(),
    ref_count: integer('ref_count').notNull().default(0),
  },
  (t) => [primaryKey({ columns: [t.account_id, t.skill_id] })],
);

export type AccountSkillInstallRow = typeof accountSkillInstalls.$inferSelect;
export type NewAccountSkillInstallRow =
  typeof accountSkillInstalls.$inferInsert;

// Amadeus#18: metadata for one streaming chat conversation - the row is
// created only AFTER the gateway's real cli_session_id comes back (its
// first successful "done" event), never optimistically before the stream
// starts, so a conversation that never got off the ground (e.g. every
// account exhausted) doesn't leave an orphaned row. The conversation's own
// text used to be deliberately unstored here (v1 cut: relied on Claude/
// Codex's own on-disk history, read back via --resume) - Amadeus#19 (Dilim
// 1) reversed that cut, see chatMessages below for where the text now lives
// and why (chatSessions stays metadata-only on purpose - one row per
// conversation, not per message).
export const chatSessions = sqliteTable('chat_sessions', {
  id: integer('id').primaryKey({ autoIncrement: true }),
  agent_id: text('agent_id'), // null when the chat targeted a raw brand, not a persona
  brand: text('brand').notNull(), // "claude" | "codex" | "ollama"
  project_id: integer('project_id'), // set when workdir came from an existing project
  chat_project_id: integer('chat_project_id'), // ChatGPT-style workspace; app-level integrity only
  adhoc_workdir: text('adhoc_workdir'), // set when workdir was a picked/typed local path instead
  cli_session_id: text('cli_session_id').notNull(),
  title: text('title').notNull(), // first user message, truncated
  created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
  // Keep the selected target on the session so resume works across devices
  // and does not depend on browser-local state.
  model: text('model'),
  account_id: text('account_id'),
  effort: text('effort'),
  fast: integer('fast', { mode: 'boolean' }),
  approval_mode: text('approval_mode'),
  // Amadeus#19 Dilim 3 follow-up: set when this row was born from editing a
  // message in another session (ChatPage's handleForkFromEdit) - the CLI
  // can't rewind history, so an edit spawns a whole new row instead of
  // mutating the old one. Lets the sidebar render forks nested under their
  // origin instead of as identically-titled siblings (dogfood finding
  // 2026-08-31: editing "senin adın ne" repeatedly produced several
  // indistinguishable same-titled rows). No DB-level FK, same convention as
  // the rest of this schema - app-level only, and a deleted parent just
  // leaves its children's parent_session_id dangling (they still render,
  // as roots, on next list()).
  parent_session_id: integer('parent_session_id'),
  // H7.2f: when the chat last had a message written to it (the person's, a
  // turn's, or an automation result). The list sorts by it; NULL falls back to
  // created_at. Renames, moves and settings never touch it.
  last_activity_at: integer('last_activity_at', { mode: 'timestamp' }),
  // When the person put the chat away; NULL is in the list. A new message in
  // the chat brings it back.
  archived_at: integer('archived_at', { mode: 'timestamp' }),
});

export type ChatSessionRow = typeof chatSessions.$inferSelect;
export type NewChatSessionRow = typeof chatSessions.$inferInsert;

// Amadeus#19 Dilim 1: the actual conversation content, one row per
// ChatTranscript.tsx TranscriptItem (apps/dashboard/src/transcript.ts) -
// same shape on purpose, zero translation layer between DB row and
// frontend model. chat_session_id has no drizzle .references() (this
// schema's existing convention - see agentSkills above - is app-level
// referential integrity, not DB-level FKs); ChatService.remove() deletes
// matching rows explicitly. seq is assigned server-side from array index
// on write (ChatService.replaceMessages), never client-supplied - it's
// what ORDER BY relies on since autoincrement id order isn't guaranteed
// to match array order after a delete+reinsert.
export const chatMessages = sqliteTable('chat_messages', {
  id: integer('id').primaryKey({ autoIncrement: true }),
  stable_id: text('stable_id'),
  chat_session_id: integer('chat_session_id').notNull(),
  seq: integer('seq').notNull(),
  kind: text('kind').notNull(), // "user" | "text" | "tool" | "thinking" | "error" | "done"
  text: text('text'),
  tool: text('tool'),
  input: text('input'), // JSON-encoded TranscriptItem.input
  output: text('output'),
  is_error: integer('is_error', { mode: 'boolean' }),
  cost_usd: real('cost_usd'),
  input_tokens: integer('input_tokens'),
  output_tokens: integer('output_tokens'),
  attachments: text('attachments'), // JSON-encoded attachment metadata for user messages
});

export type ChatMessageRow = typeof chatMessages.$inferSelect;
export type NewChatMessageRow = typeof chatMessages.$inferInsert;

export const chatAttachmentReleaseQueue = sqliteTable('chat_attachment_release_queue', {
  id: text('id').primaryKey(),
  queued_at: integer('queued_at', { mode: 'timestamp' }).notNull(),
}, (table) => [index('chat_attachment_release_queue_queued_at_idx').on(table.queued_at)]);

// Amadeus#27 6a-1: a gateway ("çalışma ortamı") registered with the centre.
// The centre is the single source of truth for agents/skills/assignments;
// environments are where turns actually run (VPS gateway, this PC's gateway,
// another PC). They authenticate like any other client - a paired device
// token (devices) - and prove liveness with heartbeats; capabilities is what
// the environment reports it can offer (which brands have a logged-in
// account there, local ollama, local MCP, computer use), so the centre never
// shows a tool as available on an environment that does not have it (spec
// 6c: "bulunmayan araçlar sunucuda varmış gibi gösterilmez").
export const environments = sqliteTable('environments', {
  id: text('id').primaryKey(), // gateway-chosen stable slug, e.g. "vps-1", "my-macbook"
  name: text('name').notNull(),
  kind: text('kind').notNull(), // vps|pc
  device_id: text('device_id'), // devices.id that registered it; null for legacy/local identities
  gateway_version: text('gateway_version'),
  capabilities: text('capabilities').notNull(), // JSON object, opaque to the centre
  registered_at: integer('registered_at', { mode: 'timestamp' }).notNull(),
  last_heartbeat_at: integer('last_heartbeat_at', {
    mode: 'timestamp',
  }).notNull(),
});

export type EnvironmentRow = typeof environments.$inferSelect;
export type NewEnvironmentRow = typeof environments.$inferInsert;

// Amadeus#27 6a-3: the Amadeus user account that protects the centre. Single
// user in practice (Amadeus is personal), but a table so a second user is a
// row, not a redesign. The password is scrypt-hashed (node:crypto, no new
// dependency); a login yields an opaque session token whose sha256 is stored
// in user_sessions - the same "only the digest is stored" rule device tokens
// follow. Clients (Electron, mobile) use the session only to reach the device
// enrollment flow; day-to-day requests carry the device token.
export const users = sqliteTable('users', {
  id: text('id').primaryKey(),
  username: text('username').notNull().unique(),
  password_hash: text('password_hash').notNull(), // scrypt$N$r$p$salt$hash
  created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
  updated_at: integer('updated_at', { mode: 'timestamp' }).notNull(),
  last_login_at: integer('last_login_at', { mode: 'timestamp' }),
});

export type UserRow = typeof users.$inferSelect;
export type NewUserRow = typeof users.$inferInsert;

// M10-112: an external sign-in (GitHub, later Google) linked to a local user.
// subject is the provider's stable account id, never an email; handle is
// only for display in Settings.
export const userIdentities = sqliteTable(
  'user_identities',
  {
    provider: text('provider').notNull(),
    subject: text('subject').notNull(),
    user_id: text('user_id').notNull(),
    handle: text('handle'),
    created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
  },
  (table) => [
    primaryKey({ columns: [table.provider, table.subject] }),
    uniqueIndex('user_identities_user_provider_idx').on(
      table.user_id,
      table.provider,
    ),
  ],
);

export type UserIdentityRow = typeof userIdentities.$inferSelect;

// M10-112 phase C: per-provider sign-in settings the backend must trust
// itself. client_id is the expected ID token audience; it is not a secret
// (the desktop client secret stays in the macOS Keychain).
export const authProviderSettings = sqliteTable('auth_provider_settings', {
  provider: text('provider').primaryKey(),
  client_id: text('client_id').notNull(),
  updated_at: integer('updated_at', { mode: 'timestamp' }).notNull(),
});

export const userSessions = sqliteTable('user_sessions', {
  id: text('id').primaryKey(),
  user_id: text('user_id').notNull(),
  token_hash: text('token_hash').notNull(),
  label: text('label').notNull(), // what logged in, e.g. "Electron on My-MacBook"
  created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
  expires_at: integer('expires_at', { mode: 'timestamp' }).notNull(),
  last_seen_at: integer('last_seen_at', { mode: 'timestamp' }),
  revoked_at: integer('revoked_at', { mode: 'timestamp' }),
  // S2: the session token is short-lived; the refresh token swaps it for a new
  // pair and is itself replaced on every use. Only digests are stored. A
  // session from before S2 has none and simply runs out. previous_refresh_hash
  // is the token just replaced: seeing it again means two holders, so the
  // session is revoked, unless it comes right after the swap (the reply may
  // have been lost on its way back).
  refresh_hash: text('refresh_hash'),
  refresh_expires_at: integer('refresh_expires_at', { mode: 'timestamp' }),
  previous_refresh_hash: text('previous_refresh_hash'),
  refresh_rotated_at: integer('refresh_rotated_at', { mode: 'timestamp' }),
});

export type UserSessionRow = typeof userSessions.$inferSelect;
export type NewUserSessionRow = typeof userSessions.$inferInsert;

// S4: append-only log of sign-in and session events, for the owner to read
// ("who signed in, from where, when"). It never holds a password, a token or
// a full address: source is "loopback" or the peer address with its host part
// masked. The service keeps only the newest rows.
export const authEvents = sqliteTable(
  'auth_events',
  {
    id: integer('id').primaryKey({ autoIncrement: true }),
    at: integer('at', { mode: 'timestamp' }).notNull(),
    kind: text('kind').notNull(), // see AUTH_EVENT_KINDS
    user_id: text('user_id'),
    session_id: text('session_id'),
    source: text('source').notNull(),
    user_agent: text('user_agent'),
    detail: text('detail'), // small JSON object, e.g. {"method":"github"}
  },
  (table) => [index('auth_events_at_idx').on(table.at)],
);

export type AuthEventRow = typeof authEvents.$inferSelect;

// Amadeus#27 6a-4: append-only log of "something in collection X changed",
// so a client can ask "what happened since id N" instead of refetching
// everything on a timer. id doubles as the cursor - SQLite's AUTOINCREMENT
// is monotonic and better-sqlite3 is synchronous and single-connection, so
// a row is visible to readers the moment its id is assigned; there is no
// window where a lower id appears after a higher one has been streamed.
// The payload is deliberately only an identity (which collection, which
// entity, created/updated/deleted): the reader refetches the real row from
// its own endpoint, so an event can never carry a stale or half-redacted
// copy of a record (skills carry secrets - see SkillSecretsService).
export const changeEvents = sqliteTable(
  'change_events',
  {
    id: integer('id').primaryKey({ autoIncrement: true }),
    collection: text('collection').notNull(), // see CHANGE_COLLECTIONS
    entity_id: text('entity_id').notNull(),
    kind: text('kind').notNull(), // created|updated|deleted
    created_at: integer('created_at', { mode: 'timestamp' }).notNull(),
  },
  (table) => [index('change_events_created_idx').on(table.created_at)],
);

export type ChangeEventRow = typeof changeEvents.$inferSelect;
export type NewChangeEventRow = typeof changeEvents.$inferInsert;

// M7 7d. One document for every paired device. The voice id is a name the
// Mac understands; another machine may fall back when that voice is missing.
export const voiceSettings = sqliteTable('voice_settings', {
  id: text('id').primaryKey(),
  document: text('document').notNull(),
  updated_at: integer('updated_at', { mode: 'timestamp' }).notNull(),
});

export type VoiceSettingsRow = typeof voiceSettings.$inferSelect;
