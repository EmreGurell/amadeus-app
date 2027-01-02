// Domain layer: framework-free shapes the app reasons about. No HTTP, no
// storage, no React here - the data layer maps wire DTOs onto these, the
// presentation layer renders them.

// How much a chat's bot may do without asking (the gateway's approval modes).
export type ApprovalMode = 'ask' | 'auto_risky' | 'full_auto';

export interface Agent {
  id: string;
  name: string;
  brand: string;
  task: string;
  // Read by the "/" skill menu: a source-only plugin skill needs an assigned CLI/bridge agent.
  engine?: string | null;
  skillIds?: string[];
  // Revision of the rendered avatar PNG the backend serves; null when the agent has none.
  avatarRev?: string | null;
  // The agent's own model (the backend's AgentView); null or absent when its account's is used.
  model?: string | null;
  // The account the agent is pinned to (AgentView.account_id); null or absent: the first active account of its brand.
  accountId?: string | null;
  // The mode its chats start in; null or absent: it asks every time.
  approvalMode?: ApprovalMode | null;
}

export const TASK_STATUSES = ['pending', 'running', 'paused', 'done', 'error'] as const;
export type TaskStatus = (typeof TASK_STATUSES)[number];

export interface Task {
  id: number;
  prompt: string;
  status: TaskStatus | (string & {});
  mode: string;
  requestedAgentId: string | null;
  assignedAgentId: string | null;
  updatedAt: string;
  output: string | null;
  errorMessage: string | null;
  completedAt: string | null;
}

// verification_pending: prefix on error_message, set by the backend's patch()
// when a task first reports status "done" - see apps/dashboard/backend's
// tasks.service.ts REVIEW_PENDING. A task in this state is not actually done
// yet; a human reviews the output/evidence and accepts or rejects it via
// TasksRepository#review before it becomes done|error for real.
export function isPendingReview(task: Task): boolean {
  return task.errorMessage?.startsWith('verification_pending:') ?? false;
}

export interface ReviewTaskInput {
  accepted: boolean;
  evidence: string;
  expectedUpdatedAt: string;
}

export interface HarnessEvent {
  seq: number;
  type: string;
  turnId?: string;
  payload?: Record<string, unknown>;
}

export interface ReplayPage {
  events: HarnessEvent[];
  nextAfterSeq: number;
  hasMore: boolean;
}

export type ConnectionState = 'idle' | 'connecting' | 'online' | 'retrying' | 'stopped';

export interface MobileConnectionConfig {
  baseUrl: string;
  deviceToken: string;
  sessionId: string;
}

export interface DeviceEnrollmentInput {
  platform: 'ios' | 'android';
  baseUrl: string;
  code: string;
  name: string;
}

// One row of the drawer's chat list. `chatProjectId` null = a loose chat; the
// wire carries more (agent, model, cli session) that the list does not need.
export interface ChatSessionSummary {
  id: number;
  title: string;
  createdAt: string;
  // When a message last landed in the chat; the list sorts by it. Absent or null: createdAt stands in.
  lastActivityAt?: string | null;
  chatProjectId: number | null;
  // When it was put away; such a chat is only in the archive.
  archivedAt?: string | null;
  parentSessionId: number | null;
  brand?: string | null;
  // The chat's agent; sidebar rows show its avatar when it has one.
  agentId?: string | null;
}

export interface ChatProjectSummary {
  id: number;
  name: string;
}

// A stored chat with the target and CLI identity needed to continue it. The
// drawer only reads the Summary part.
export interface ChatSessionRecord extends ChatSessionSummary {
  agentId: string | null;
  brand: string;
  model: string | null;
  accountId: string | null;
  effort: string | null;
  fast: boolean;
  cliSessionId: string;
  projectId: number | null;
  adhocWorkdir: string | null;
  // The mode chosen for this chat; null: its agent's.
  approvalMode: ApprovalMode | null;
}

// What can be changed about a stored chat.
export interface ChatSessionChange { title?: string; archived?: boolean; chatProjectId?: number | null; approvalMode?: ApprovalMode }

export interface NewChatSessionInput {
  agentId: string | null;
  brand: string;
  // Brand targets only; an agent target carries none of these (the backend rejects them together).
  model?: string;
  accountId?: string;
  effort?: string;
  approvalMode?: ApprovalMode;
  cliSessionId: string;
  title: string;
  // A chat started inside a chat project; the backend keeps it with the project's instructions and sources.
  chatProjectId?: number;
}

// Head of a stored transcript: how many items and the database id of the last one.
export interface TranscriptHead {
  count: number;
  lastId: number | null;
}

// The head and the item ids it describes, read in one backend transaction.
export interface TranscriptSnapshot extends TranscriptHead {
  itemIds: string[];
}

// A skill that can be attached to a chat message with the "/" menu.
export interface PromptSkill {
  id: string;
  name: string;
  description: string;
  // What decides whether the selected chat target can use it (see application/chat-skills.ts).
  active: boolean;
  gatewaySynced: boolean;
  source: string;
  content: string | null;
}

// A signed-in provider account; the model catalog is read per brand and account.
export interface BrandAccount {
  id: string;
  brand: string;
  active: boolean;
  // The account's own model (AccountView.model); a native agent without a model of its own runs on it.
  model?: string | null;
}

// An account as the read-only account screen shows it (GET /accounts, the phone's narrower view). Deliberately no key,
// key reference, file path or full URL: the backend does not send them to a phone, and the parser would not copy them.
export interface AccountSummary extends BrandAccount {
  // The account's credential kind (backend AccountView.auth: subscription-cli, oauth-token, api-key); null if unknown.
  auth: string | null;
  local: boolean;
  // Public host name of the brand's catalog server the account talks to (backend PhoneAccountView.endpoint_host); null
  // when none is known, when the target is local, or when the account uses its own URL.
  endpointHost: string | null;
  // The account talks to a URL of its own (backend PhoneAccountView.endpoint_custom); its host is never sent.
  endpointCustom: boolean;
}

export interface CatalogModel {
  id: string;
  label: string;
  efforts: string[];
  defaultEffort?: string;
}

export interface ModelCatalog {
  accountId: string;
  models: CatalogModel[];
}

// A chat project: instructions and sources shared by the chats inside it. Icon and
// color are the desktop's names; the phone shows the folder glyph for all of them.
export interface ChatProject {
  id: number;
  name: string;
  icon: string;
  color: string;
  instructions: string;
  // The repository the project is bound to, if any (its chats run in that checkout).
  repoName: string | null;
  // That repository's checkout folder; a chat started in the project runs there.
  repoPath: string | null;
  createdAt: string;
  updatedAt: string;
}

export interface ChatProjectInput {
  name: string;
  instructions?: string;
}

export interface ChatProjectPatch {
  name?: string;
  instructions?: string;
}

export type ProjectSession = ChatSessionRecord & { lastMessagePreview: string | null };

export type ProjectSourceKind = 'file' | 'text' | 'url' | 'vault';
export type ProjectSourceStatus = 'pending' | 'ready' | 'error';

export interface ProjectSource {
  id: number;
  projectId: number;
  kind: ProjectSourceKind;
  title: string;
  url: string | null;
  vaultRef: string | null;
  sizeBytes: number;
  status: ProjectSourceStatus;
  error: string | null;
  summary: string;
  createdAt: string;
}

export interface ProjectSourceDetail extends ProjectSource {
  content: string;
}

export interface ChatSearchHit {
  id: number;
  title: string;
  brand: string;
  createdAt: string;
  match: { kind: 'title' | 'message'; role: 'user' | 'assistant' | null; snippet: string; matchStart: number; matchLength: number };
}

// A vault note found by the server's search. `path` is relative to the vault.
export interface VaultSearchHit {
  path: string;
  title: string;
  snippet: string;
}

export interface VaultSearchResult {
  // "keyword": the server fell back to plain word matching (no embedding model); the phone labels it so.
  mode: 'keyword' | 'hybrid';
  hits: VaultSearchHit[];
}

// The person's notes, read-only on the phone (H4.4d).
export interface NoteEntry {
  path: string;
  // A folder's name, or a note's title.
  name: string;
  folder: boolean;
  // How many notes a folder holds, when the server counted them.
  notes?: number;
}

export interface NoteText {
  path: string;
  content: string;
}

// [[target]] of a note and the note it names.
export interface NoteLink {
  target: string;
  path: string;
}

// One file of the bots' memory; id is the agent's or the chat project's.
export interface MemoryFile {
  layer: 'shared' | 'project' | 'agent';
  id: string;
  name: string;
  file: 'USER' | 'MEMORY' | 'ARCHIVE';
  text: string;
}

// A file the person picked on the phone, before it is uploaded.
export interface PickedFile {
  uri: string;
  name: string;
  mimeType: string;
  // Null when the picker could not tell; the server enforces its own limit anyway.
  size: number | null;
}

// What the chosen agent or model accepts as attachments.
export interface AttachmentCapabilities {
  image: boolean;
  pdf: boolean;
  text: boolean;
  reason: string | null;
}

// The chat target the capabilities are asked for: an agent, or a brand with its model and account.
export interface AttachmentTarget {
  agentId?: string;
  // An agent target's own model (H3.6b): part of the answer's key, so a changed model asks again. Not sent: the
  // gateway resolves the agent's model itself, and a CLI agent's question must stay agent_id alone.
  agentModel?: string;
  brand?: string;
  model?: string;
  accountId?: string;
}
