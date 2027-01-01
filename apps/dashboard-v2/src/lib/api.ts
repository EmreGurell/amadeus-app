import { Channel, invoke } from "@tauri-apps/api/core";
import { listen } from "@tauri-apps/api/event";
import { bodylessTargetTail, resolveSessionPath, targetTail } from "@/lib/session-ref";
import { t, tServerBody } from "@amadeus/chat-core/i18n";

export type ApiService = "backend" | "gateway" | "ollama";

export type ProviderKind = "cloud_cli" | "local" | "api" | "coming_soon";

export interface Provider {
  id: string;
  label: string;
  unit: string;
  kind: ProviderKind;
  // One login for the whole computer: no second account.
  single_login?: boolean;
  logo_id: string;
  login_hint?: string;
  // Kind "api" only: the provider's own address (absent: the user writes one) and whether it needs a key.
  base_url?: string;
  key_required?: boolean;
}

export interface AccountStatus {
	id: string;
	brand: string;
	local?: boolean;
	command?: string | null;
	auth?: string | null;
	// The name of the file the key is kept in; the key itself is never sent here.
	secret_ref?: string | null;
	base_url?: string | null;
	model: string | null;
  active: boolean;
  in_cooldown: boolean;
  cooldown_until: string | null;
}

export interface ModelCatalogEntry {
  id: string;
  label: string;
  reasoning_efforts?: string[];
  default_reasoning_effort?: string;
  fast_supported: boolean;
  fast_description?: string;
  capabilities?: string[] | null;
  image_input?: boolean;
  context_window?: number;
}

export interface ModelCatalogResponse {
  models: ModelCatalogEntry[];
  account_id: string;
}

export interface AccountLoginJob {
  session_id: string;
  status: string;
  auth_url?: string;
  user_code?: string;
  error_message?: string;
  /** The CLI is not installed, or `outdated`; its vendor's one-line installer. */
  install_command?: string;
  outdated?: boolean;
  /** The installer is at work; the login comes after it. */
  installing?: boolean;
  /** The CLI waits for a code the person copies from the sign-in page. Older servers omit it. */
  needs_code?: boolean;
}

const BACKEND_READY_EVENT = "backend-ready";
const GATEWAY_READY_EVENT = "gateway-ready";

export function onBackendReady(cb: () => void): Promise<() => void> {
  return listen(BACKEND_READY_EVENT, cb).catch((error: unknown) => {
    console.warn("Servis hazır olayı dinlenemedi:", error);
    return () => {};
  });
}

export function onGatewayReady(cb: () => void): Promise<() => void> {
  return listen(GATEWAY_READY_EVENT, cb).catch((error: unknown) => {
    console.warn("Gateway hazır olayı dinlenemedi:", error);
    return () => {};
  });
}

export interface Project {
  id: number;
  name: string;
  repo_path: string;
  vault_note: string;
  github_url?: string | null;
  default_branch?: string | null;
}

export interface RoomParticipant {
  agent_id: string;
  session_id: string;
  joined_at: string;
  left_at?: string | null;
  running: boolean;
  running_turn_id?: string;
  running_since?: string | null;
}

export interface GroupRoom {
  id: string;
  kind: "group" | "subagent";
  title?: string;
  start_error?: string;
  status: string;
  close_reason?: string;
  work_dir: string;
  max_turns: number;
  max_cost_usd: number;
  total_turns: number;
  total_cost_usd: number;
  created_at: string;
  closed_at?: string | null;
  participants: RoomParticipant[];
  last_message_by?: string;
  last_message?: string;
  last_message_at?: string | null;
}

export interface GroupMessage {
  seq: number;
  agent_id: string;
  type: "message" | "invite" | "leave" | "room_closed" | "system" | "user_notice" | "user_file" | "user_artifact" | "result";
  content: string;
  // What a delivery type hands to the person (H7.3e-2); read through group-delivery.ts.
  delivery?: unknown;
  mentions?: string[];
  turn_id?: string;
  files?: { path: string; insertions: number; deletions: number }[];
  files_ready?: boolean;
  created_at: string;
}

export interface GroupPostResult {
  seq: number;
  unknown_mentions?: string[];
  dispatch_failed?: string[];
  delivered_to_chat?: string[];
  no_mentions?: boolean;
}

export interface GitFileStat {
  path: string;
  status: string;
  insertions: number;
  deletions: number;
}

export interface ProjectGitStatus {
  branch: string;
  dirty: boolean;
  has_commits: boolean;
  dirty_files: string[];
  dirty_files_truncated: boolean;
  dirty_file_count: number;
  has_upstream: boolean;
  ahead_of_upstream: number;
  insertions: number;
  deletions: number;
  file_stats: GitFileStat[];
  file_stats_truncated: boolean;
  branches: string[];
  branches_truncated: boolean;
  line_counts_truncated?: boolean;
  remote_refresh_error?: string;
}

export interface ProjectCommitResult {
  committed: boolean;
  commit_sha?: string;
  pushed: boolean;
  status: ProjectGitStatus;
}

export type SkillType = "prompt" | "mcp";
export type SkillSource = "github" | "authored";

export interface SkillConnection {
  transport: "stdio" | "http";
  command?: string;
  args?: string[];
  env?: Record<string, string>;
  url?: string;
  bearer_token_env?: string;
  /** The token came from a browser sign-in, renewed by the backend; "expired" asks for a new one. */
  oauth?: "signed_in" | "expired";
  timeout?: number;
  observe_tool?: string;
}

export interface DashboardSkill {
  id: string;
  name: string;
  description: string;
  type: SkillType;
  source: SkillSource;
  repo_url: string | null;
  ref: string | null;
  source_path: string | null;
  tags: string[];
  content: string | null;
  connection: SkillConnection | null;
  gateway_synced: boolean;
  cleanup_failed: boolean;
  active: boolean;
  created_at: string;
  updated_at: string;
  assigned_agent_count: number;
  /** A connection the chats with no bot chosen may use too; absent on older backends. */
  botless?: boolean;
  plugin_id?: string | null;
}

export type PluginTrust = "talimat" | "program" | "desteklenmeyen";

export interface PluginInspection {
  inspection_id: string;
  name: string;
  description: string;
  version: string | null;
  source: string;
  commit: string | null;
  trust: PluginTrust;
  install: {
    kind: "skill" | "command";
    name: string;
    description: string;
    path: string;
    chars: number;
    missing_files: string[];
    // The text that would be installed, masked and bounded (H8.2-3 review 2).
    body_lines?: PluginBodyLine[];
    body_truncated?: boolean;
    more_lines?: number;
    not_fully_shown?: boolean;
  }[];
  skipped: { kind: string; name: string; detail: string; reason: string }[];
  warnings: string[];
  sentences: string[];
}

export interface DashboardPlugin {
  id: string;
  name: string;
  description: string;
  version: string | null;
  source: string;
  commit: string | null;
  marketplace_plugin?: string | null;
  trust: PluginTrust;
  skill_count: number;
  // MCP servers the package declares, and how many were added (H8.2-2).
  connections?: { total: number; added: number };
  active: boolean;
  cleanup_failed: boolean;
  // An update died half way; "Güncellemeyi denetle" finishes it.
  unfinished_update?: boolean;
  created_at: string;
}

// H8.2-5a: a plugin list the person added (a cleaned snapshot of its marketplace.json).
export interface PluginMarketplaceEntry {
  name: string;
  description: string;
  version: string | null;
  // An older backend, or a list read before it knew categories, does not send it.
  category?: string;
  status: "kurulu" | "kurulabilir" | "desteklenmiyor";
  reason?: string;
  installed_plugin_id?: string;
  // H8.2-5b: another installed plugin already holds every part of this entry.
  covered_by?: string;
  extras: { kind: string; detail: string; reason: string }[];
}

export interface PluginMarketplace {
  id: string;
  name: string;
  source: string;
  source_url: string;
  source_ref: string | null;
  source_subdir: string | null;
  commit: string | null;
  plugin_count: number;
  // Entries beyond the limit, and entries without a usable name.
  omitted: number;
  invalid: number;
  created_at: string;
  refreshed_at: string;
  plugins: PluginMarketplaceEntry[];
}

export interface PluginConnection {
  server: string;
  transport: "stdio" | "http" | "unknown";
  status: "eklenmedi" | "eklendi" | "desteklenmiyor" | "yeniden_onay";
  // An older backend does not send it.
  supported?: boolean;
  reason?: string;
  command_line?: string;
  url?: string;
  host?: string;
  fields: { name: string; secret: boolean; default?: string }[];
  warnings: string[];
  // Set for a connection waiting for approval: may its secrets follow it to
  // the new definition (is the target the same)?
  keeps_secrets?: boolean;
}

export interface PluginConnectionShape {
  transport: "stdio" | "http" | "unknown";
  supported: boolean;
  reason?: string;
  command_line?: string;
  url?: string;
  env_names: string[];
}

// A line cut by the backend carries cut: true and its full length in chars.
export interface PluginDiffLine { op: "+" | "-" | " "; text: string; cut?: boolean; chars?: number }
export interface PluginBodyLine { text: string; cut?: boolean; chars?: number }

// POST /plugins/:id/check-update (H8.2-3).
export interface PluginUpdateCheck {
  status: "guncel" | "sabit" | "degisti";
  message?: string;
  update_id?: string;
  from: { commit: string | null; version: string | null };
  to?: { commit: string | null; version: string | null };
  trust_from: PluginTrust;
  trust_to?: PluginTrust;
  changed: { kind: string; name: string; diff: PluginDiffLine[]; truncated: boolean; more_lines: number; note?: string; edited_locally: boolean; not_fully_shown: boolean }[];
  added: { kind: string; name: string; description: string; body_lines: PluginBodyLine[]; body_truncated: boolean; more_lines: number; not_fully_shown: boolean }[];
  removed: { kind: string; name: string; assigned_to: string[] }[];
  connections: { server: string; change: "yeni" | "kaldirildi" | "degisti"; old?: PluginConnectionShape; new?: PluginConnectionShape; has_connection: boolean; keeps_secrets?: boolean }[];
  skipped_changes: { change: "yeni" | "kaldirildi"; kind: string; name: string; detail: string; reason: string }[];
  warnings: string[];
  // Items (changed or new) of which something stayed unseen.
  not_fully_shown_count: number;
}

export interface PluginUpdated {
  skills_updated: number;
  skills_added: number;
  skills_removed: number;
  connections_removed: number;
  connections_reapproval: number;
  unsynced: number;
  cleanup_failed: number;
}

export type ApprovalMode = "ask" | "auto_risky" | "full_auto";
// A chat's permission preset (H5.1f): plan mode, or one of the approval modes. The ids are fixed by the gateway
// (GET /v1/chat/permission-presets); the client keeps its own labels (permission-preset-picker.tsx).
export type PermissionPreset = "plan" | ApprovalMode;
// GET/POST /v1/chat/permission-preset: preset "" means no stored mode (the client shows its own default);
// approval_mode is the mode under plan mode too. POST adds applied (whether the live gate took it).
export interface ChatPermissionPresetResponse {
  session_id: string;
  preset: PermissionPreset | "";
  approval_mode?: ApprovalMode | "";
  plan_mode: boolean;
  plan_source?: string;
  applied?: boolean;
}

export interface ChatSession {
  approval_mode?: ApprovalMode | null;
  id: number;
  agent_id: string | null;
  brand: string;
  model: string | null;
  account_id: string | null;
  effort: string | null;
  fast: boolean | null;
  project_id: number | null;
  adhoc_workdir: string | null;
  cli_session_id: string;
  title: string;
  created_at: string;
  // When a message last landed in the chat; absent from an older backend, then created_at stands in.
  last_activity_at?: string | null;
  // Set while the chat is put away; absent from an older backend, which has no archive.
  archived_at?: string | null;
  parent_session_id: number | null;
  chat_project_id?: number | null;
  // Set on a server's chat whose project was deleted there: it has no folder to run in.
  project_missing?: boolean;
}

export const CHAT_PROJECT_ICONS = [
  "folder", "code", "pen", "book", "chart", "star", "heart", "globe", "flask", "briefcase",
] as const;
export type ChatProjectIcon = (typeof CHAT_PROJECT_ICONS)[number];

export const CHAT_PROJECT_COLORS = [
  "gray", "red", "orange", "yellow", "green", "blue", "purple", "pink",
] as const;
export type ChatProjectColor = (typeof CHAT_PROJECT_COLORS)[number];

export interface ChatProject {
  id: number;
  name: string;
  icon: ChatProjectIcon;
  color: ChatProjectColor;
  instructions: string;
  repo?: Pick<Project, "id" | "name" | "repo_path" | "github_url" | "default_branch"> | null;
  created_at: string;
  updated_at: string;
}

// A folder just linked in the settings is on the project before the list of folders is read again; without it the
// composer would hold the first message back.
export function withLinkedFolder(projects: Project[], repo: ChatProject["repo"]): Project[] {
  return repo && !projects.some((item) => item.id === repo.id) ? [...projects, { ...repo, vault_note: repo.name }] : projects;
}

export type ProjectSourceKind = "file" | "text" | "url" | "vault";
export type ProjectSourceStatus = "pending" | "ready" | "error";
export type ProjectSourceSummaryStatus = "pending" | "ready" | "failed";

export interface ProjectSource {
  id: number;
  project_id: number;
  kind: ProjectSourceKind;
  title: string;
  mime: string | null;
  url: string | null;
  vault_ref: string | null;
  ref_kind: "note" | "folder" | null;
  ref_count: number | null;
  size_bytes: number;
  status: ProjectSourceStatus;
  summary_status: ProjectSourceSummaryStatus;
  error: string | null;
  summary: string;
  has_file: boolean;
  created_at: string;
  updated_at: string;
}

export interface ProjectSourceDetail extends ProjectSource {
  content: string;
}

export interface VaultEntry {
  path: string;
  name: string;
  type: "folder" | "note";
  notes?: number;
  notes_capped?: boolean;
}

export type ChatProjectSession = ChatSession & {
  chat_project_id: number | null;
  last_message_preview: string | null;
};

export interface ChatProjectInput {
  name: string;
  icon: ChatProjectIcon;
  color: ChatProjectColor;
  instructions?: string;
  repo_id?: number | null;
}

export type ChatProjectPatch = Partial<ChatProjectInput>;

export interface ChatProjectDeleteResult {
  status: "deleted";
}

export interface ChatMessageItem {
  kind: string;
  text?: string | null;
  tool?: string | null;
  input?: unknown;
  output?: string | null;
  is_error?: boolean | null;
  cost_usd?: number | null;
  input_tokens?: number | null;
  output_tokens?: number | null;
  attachments?: { id: string; name: string; kind: "image" | "pdf" | "text"; mime: string; size: number }[] | null;
}

export interface Agent {
  approval_mode?: ApprovalMode | null;
  id: string;
  name: string;
  description?: string;
  brand: string;
  engine: string | null;
  // The agent's own model (the backend's AgentView); null or absent when the account's is used.
  model?: string | null;
  // The account the agent is pinned to (the backend's AgentView); null or absent: the brand's first active one.
  account_id?: string | null;
  skill_ids?: string[];
  disabled: boolean;
  // First 16 hex of the stored avatar PNG's sha256; null when the backend has no
  // avatar. Absent on a backend older than agent avatars.
  avatar_rev?: string | null;
}

export type RuleWeekday = "sun" | "mon" | "tue" | "wed" | "thu" | "fri" | "sat";

export type RuleTriggerConfig =
  | { type: "interval"; every_minutes: number }
  | { type: "daily"; at: string }
  | { type: "weekly"; days: RuleWeekday[]; at: string }
  | { type: "once"; at: string }
  | { type: "event"; name: string; source_skill_id?: string; filters?: { sender?: string; subject_contains?: string } }
  | { type: "status"; name: "email.unread"; source_skill_id: string; every_minutes: number; remind_while_true: boolean; filters?: { sender?: string; subject_contains?: string } };

export type RoutineSource =
  | { type: "skill"; skill_id: string }
  | { type: "memory"; scope: string }
  | { type: "open_work" };

export type RoutineDeliveryTarget =
  | { type: "agent_chat" }
  // H7.2d: an agent's rule writes its accepted result into the chat that made it. The backend sets it; the form never does.
  | { type: "origin_chat"; chat_session_id: number }
  | { type: "connector"; skill_id: string; destination: string };

export interface RuleDraft {
  name: string;
  prompt: string;
  trigger_config: RuleTriggerConfig;
  project_id: number | null;
  sources: RoutineSource[];
  delivery_targets: RoutineDeliveryTarget[];
  warning?: string;
}

export interface Rule {
  id: number;
  name: string;
  enabled: boolean;
  trigger_kind: "schedule" | "event" | "status";
  trigger_config: RuleTriggerConfig;
  prompt: string;
  requested_agent_id: string | null;
  mode: "single" | "loop";
  project_id: number | null;
  target_agent_id: string | null;
  target_brand: string | null;
  target_model: string | null;
  target_account_id: string | null;
  target_effort: string | null;
  target_fast: boolean | null;
  runner: "desktop" | "server" | "any";
  pre_approved: string[];
  sources: RoutineSource[];
  delivery_targets: RoutineDeliveryTarget[];
  timezone: string;
  created_at: string;
  // Counts edits to the rule; sent back as expected_revision so a stale editor gets a 409. Absent on an older backend.
  revision?: number;
  updated_at: string;
  last_run_at: string | null;
  next_run_at: string | null;
  // Who set the rule up (H7.2a). Set at create and never edited; absent on an older backend, which reads as the user's.
  created_via?: "user" | "agent";
  created_session_id?: string | null;
  created_agent_id?: string | null;
  // H7.2b: when an agent's repeating rule closes by itself; null or absent: never. `expired`: that time has passed.
  expires_at?: string | null;
  expired?: boolean;
  // H7.2d: where the accepted result is written; null or absent: no chat.
  delivers_to?: "origin_chat" | "result_chat" | null;
}

export type TaskStatus = "pending" | "running" | "paused" | "done" | "error";

export interface RuleRun {
  id: number;
  rule_id: number;
  fired_at: string;
  origin: string;
  event_name: string | null;
  task_id: number | null;
  outcome: "created" | "skipped" | "error";
  detail: Record<string, unknown> | null;
  task_status?: TaskStatus | null;
  task_updated_at?: string | null;
  task_error?: string | null;
  task_error_truncated?: boolean;
}

export interface RuleRunOutputPreview {
  task_id: number | null;
  status: TaskStatus | null;
  output_preview: string;
  output_truncated: boolean;
  error_preview: string;
  error_truncated: boolean;
}

export type RecentRuleRun = Pick<RuleRun, "id" | "fired_at" | "origin" | "outcome" | "task_id"> & {
  task_status: TaskStatus | null;
  task_review_pending: boolean;
  task_cancelled?: boolean;
  detail?: RuleRun["detail"];
  classification: "success" | "failure" | "pending" | "neutral";
};

export interface RuleRunSummaryDay {
  date: string;
  success: number;
  failed: number;
  total: number;
}

export interface RuleRunSummaryEntry extends Omit<RuleRunSummaryDay, "date"> {
  daily: RuleRunSummaryDay[];
  last_run: RecentRuleRun | null;
}

export interface RuleRunSummary {
  days: RuleRunSummaryDay[];
  rules: Record<string, RuleRunSummaryEntry>;
}

export type StoredAvatar =
  | { kind: "image"; dataUrl: string }
  | { kind: "character"; definition: unknown };

export interface AvatarLibraryEntry {
  id: string;
  name: string;
  definition: unknown;
}

type StreamMessage = { kind: "line"; line: string } | { kind: "headers"; turn_id: string | null } | { kind: "end" };

export class ApiError extends Error {
  readonly body: string;
  /** As the service wrote it, for code that looks for a known sentence in it; `body` is in the app's language. */
  readonly raw: string;
  constructor(public status: number, body: string) {
    const shown = tServerBody(body);
    super(shown);
    this.body = shown;
    this.raw = body;
    this.name = "ApiError";
  }
}

interface ApiRawResponse {
  status: number;
  body: string;
}

function decodeApiResponse<T>(response: ApiRawResponse): T {
  if (response.status < 200 || response.status >= 300) {
    throw new ApiError(response.status, response.body);
  }
  return response.body ? (JSON.parse(response.body) as T) : (undefined as T);
}

// Where a request goes: an explicit target, or the server a `/chat/sessions/<id>`
// path belongs to; otherwise this Mac.
function routeOf(path: string, target: string | undefined): { path: string; target: string | undefined } {
  const resolved = resolveSessionPath(path);
  return { path: resolved.path, target: target && target !== "local" ? target : resolved.target };
}

export async function apiJson<T>(
  service: ApiService,
  method: string,
  path: string,
  body?: unknown,
  timeoutMs?: number,
  idempotencyKey?: string,
  target?: string,
): Promise<T> {
  let response: ApiRawResponse;
  const where = routeOf(path, target);
  try {
    response = await invoke("api_request", {
      service,
      method,
      path: where.path,
      body,
      ...(where.target ? { target: where.target } : {}),
      ...(timeoutMs !== undefined ? { timeoutMs } : {}),
      ...(idempotencyKey !== undefined ? { idempotencyKey } : {}),
    });
  } catch (error) {
    throw new ApiError(0, String(error));
  }
  return decodeApiResponse<T>(response);
}

export function listChatProjects(): Promise<ChatProject[]> {
  return apiJson<ChatProject[]>("backend", "GET", "/chat-projects");
}

export function getChatProject(projectId: number): Promise<ChatProject> {
  return apiJson<ChatProject>("backend", "GET", `/chat-projects/${projectId}`);
}

export function createChatProject(input: ChatProjectInput): Promise<ChatProject> {
  return apiJson<ChatProject>("backend", "POST", "/chat-projects", input);
}

export function updateChatProject(projectId: number, patch: ChatProjectPatch): Promise<ChatProject> {
  return apiJson<ChatProject>("backend", "PATCH", `/chat-projects/${projectId}`, patch);
}

export function deleteChatProject(projectId: number): Promise<ChatProjectDeleteResult> {
  return apiJson<ChatProjectDeleteResult>("backend", "DELETE", `/chat-projects/${projectId}`);
}

export function listChatProjectSessions(projectId: number): Promise<ChatProjectSession[]> {
  return apiJson<ChatProjectSession[]>("backend", "GET", `/chat-projects/${projectId}/sessions`);
}

export function listProjectSources(projectId: number): Promise<ProjectSource[]> {
  return apiJson<ProjectSource[]>("backend", "GET", `/chat-projects/${projectId}/sources`);
}

export function getProjectSource(projectId: number, sourceId: number): Promise<ProjectSourceDetail> {
  return apiJson<ProjectSourceDetail>("backend", "GET", `/chat-projects/${projectId}/sources/${sourceId}`);
}

export function addProjectSourceFile(projectId: number, input: { name: string; content_base64: string }): Promise<ProjectSourceDetail> {
  return apiJson<ProjectSourceDetail>("backend", "POST", `/chat-projects/${projectId}/sources/file`, input);
}

export function addProjectSourceText(projectId: number, input: { title: string; text: string }): Promise<ProjectSourceDetail> {
  return apiJson<ProjectSourceDetail>("backend", "POST", `/chat-projects/${projectId}/sources/text`, input);
}

export function addProjectSourceUrl(projectId: number, input: { url: string }): Promise<ProjectSourceDetail> {
  return apiJson<ProjectSourceDetail>("backend", "POST", `/chat-projects/${projectId}/sources/url`, input);
}

export function addProjectSourceVault(projectId: number, input: { ref: string }): Promise<ProjectSourceDetail> {
  return apiJson<ProjectSourceDetail>("backend", "POST", `/chat-projects/${projectId}/sources/vault`, input);
}

export function refreshProjectSource(projectId: number, sourceId: number): Promise<ProjectSourceDetail> {
  return apiJson<ProjectSourceDetail>("backend", "POST", `/chat-projects/${projectId}/sources/${sourceId}/refresh`);
}

export async function browseVault(path = "", query = ""): Promise<VaultEntry[]> {
  const params = new URLSearchParams({ path, q: query });
  const response = await apiJson<{ entries: VaultEntry[] | null }>("gateway", "GET", `/v1/vault/browse?${params}`);
  const entries = response.entries ?? [];
  if (!query.trim()) return entries;
  // Search omits folder counts; resolve them instead of displaying a misleading zero.
  return Promise.all(entries.map(async (entry) => {
    if (entry.type !== "folder" || entry.notes !== undefined) return entry;
    const ref = new URLSearchParams({ ref: entry.path });
    const resolved = await apiJson<Pick<VaultEntry, "notes" | "notes_capped">>("gateway", "GET", `/v1/vault/resolve?${ref}`);
    return { ...entry, notes: resolved.notes ?? 0, notes_capped: resolved.notes_capped ?? false };
  }));
}

export function deleteProjectSource(projectId: number, sourceId: number): Promise<{ status: "deleted" }> {
  return apiJson<{ status: "deleted" }>("backend", "DELETE", `/chat-projects/${projectId}/sources/${sourceId}`);
}

export function getChatSessionMessages(sessionId: number): Promise<ChatMessageItem[]> {
  return apiJson<ChatMessageItem[]>("backend", "GET", `/chat/sessions/${sessionId}/messages`);
}

export function updateChatSessionChatProject(sessionId: number, chatProjectId: number | null): Promise<void> {
  return apiJson<void>("backend", "PATCH", `/chat/sessions/${sessionId}`, { chat_project_id: chatProjectId });
}

export async function archiveChatSession(sessionId: number, archived: boolean): Promise<void> {
  const row = await apiJson<Partial<ChatSession> | undefined>("backend", "PATCH", `/chat/sessions/${sessionId}`, { archived });
  // A backend without an archive ignores the field and answers with the unchanged chat.
  if (row?.archived_at === undefined) throw new ApiError(501, "archive_unsupported");
}

export interface AgentAvatarUpload {
  image: { mime: "image/png"; base64: string };
  // Opaque to the backend: which avatar system drew the PNG and its definition.
  source: { system: string; data: unknown } | null;
}

// Same destination as saveAgent (`env`: this Mac's backend, or a server's), so an agent and
// its avatar always land on the same server.
export function putAgentAvatar(agentId: string, body: AgentAvatarUpload, env?: string): Promise<{ rev: string; updated_at: string }> {
  return apiJson<{ rev: string; updated_at: string }>("backend", "PUT", `/agents/${encodeURIComponent(agentId)}/avatar`, body, ...targetTail(env));
}

export function deleteAgentAvatar(agentId: string, env?: string): Promise<{ status: "deleted" }> {
  return apiJson<{ status: "deleted" }>("backend", "DELETE", `/agents/${encodeURIComponent(agentId)}/avatar`, ...bodylessTargetTail(env));
}

export function apiJsonCancellable<T>(
  service: ApiService,
  method: string,
  path: string,
  body: unknown,
  timeoutMs?: number,
  target?: string,
): { promise: Promise<T>; cancel: () => Promise<void> } {
  const requestId = crypto.randomUUID();
  let cancelPromise: Promise<void> | null = null;
  const cancel = () => {
    if (!cancelPromise) {
      cancelPromise = invoke<void>("api_request_cancel", { requestId }).catch((error: unknown) => {
        console.warn("API isteği iptal edilemedi:", error);
      });
    }
    return cancelPromise;
  };
  const where = routeOf(path, target);
  const invoked = invoke<ApiRawResponse>("api_request", {
    service,
    method,
    path: where.path,
    body,
    requestId,
    ...(where.target ? { target: where.target } : {}),
    ...(timeoutMs !== undefined ? { timeoutMs } : {}),
  });
  const promise = invoked.then((response) => decodeApiResponse<T>(response)).catch((error: unknown) => {
    if (error instanceof ApiError) throw error;
    throw new ApiError(0, String(error));
  });
  return { promise, cancel };
}

export async function apiJsonWithTimeout<T>(
  service: ApiService,
  method: string,
  path: string,
  body: unknown,
  timeoutMs: number,
  signal?: AbortSignal,
  target?: string,
): Promise<T> {
  const request = apiJsonCancellable<T>(service, method, path, body, timeoutMs, target);
  let timeoutId: ReturnType<typeof setTimeout> | undefined;
  let abortListener: (() => void) | undefined;
  try {
    const promises = [request.promise, new Promise<T>((_, reject) => {
      timeoutId = setTimeout(() => {
        void request.cancel();
        reject(new ApiError(408, t("İstek zaman aşımına uğradı")));
      }, timeoutMs);
    })];
    if (signal) {
      const aborted = new Promise<T>((_, reject) => {
        abortListener = () => {
          void request.cancel();
          reject(new ApiError(0, t("İstek iptal edildi")));
        };
        if (signal.aborted) abortListener();
        else signal.addEventListener("abort", abortListener, { once: true });
      });
      promises.push(aborted);
    }
    return await Promise.race(promises);
  } finally {
    if (timeoutId !== undefined) clearTimeout(timeoutId);
    if (signal && abortListener) signal.removeEventListener("abort", abortListener);
  }
}

export function apiStream(
  service: ApiService,
  method: string,
  path: string,
  body: unknown,
  onLine: (line: string) => void,
  onHeaders?: (turnId: string | null) => void,
  target?: string,
): { done: Promise<void>; cancel: () => Promise<void> } {
  const streamId = crypto.randomUUID();
  const channel = new Channel<StreamMessage>();
  let resolveEnd!: () => void;
  const ended = new Promise<void>((resolve) => { resolveEnd = resolve; });
  channel.onmessage = (message) => {
    if (message.kind === "line") onLine(message.line);
    else if (message.kind === "headers") onHeaders?.(message.turn_id);
    else resolveEnd();
  };
  const where = routeOf(path, target);
  const invoked = invoke<void>("api_stream", {
    service,
    method,
    path: where.path,
    body,
    streamId,
    ...(where.target ? { target: where.target } : {}),
    onLine: channel,
  });
  return {
    done: Promise.all([invoked, ended]).then(() => undefined),
    cancel: () => invoke<void>("api_stream_cancel", { streamId }),
  };
}
