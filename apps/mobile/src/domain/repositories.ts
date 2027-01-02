import type { BotDetail, BotForm, BotSkill } from './bot.ts';
// Ports the application layer depends on. The data layer implements these
// against the real gateway/backend; tests implement them in-memory - the
// application layer and presentation hooks never import `fetch` or
// `expo-secure-store` directly.
import type { AttachmentMetadata, ServerResume, ServerResumeAnswer, WireItem } from '@amadeus/chat-core';
import type {
  AccountSummary, Agent, AttachmentCapabilities, AttachmentTarget, BrandAccount, ChatProject, ChatProjectInput, ChatProjectPatch, ChatProjectSummary, ChatSearchHit, ChatSessionChange, ChatSessionRecord, DeviceEnrollmentInput, MemoryFile, MobileConnectionConfig, ModelCatalog, NewChatSessionInput, NoteEntry, NoteLink, NoteText, PickedFile, ProjectSession, ProjectSource, ProjectSourceDetail, PromptSkill, ReplayPage, ReviewTaskInput, Task, TranscriptHead, TranscriptSnapshot, VaultSearchHit, VaultSearchResult,
} from './entities.ts';

export interface AgentsRepository {
  list(config: MobileConnectionConfig): Promise<Agent[]>;
}

export interface BotsRepository {
  get(config: MobileConnectionConfig, id: string): Promise<BotDetail>;
  create(config: MobileConnectionConfig, id: string, form: BotForm): Promise<BotDetail>;
  // `brandChanged`: what belongs to the former provider (account, engine, extra arguments) is cleared.
  update(config: MobileConnectionConfig, id: string, form: BotForm, brandChanged: boolean): Promise<BotDetail>;
  remove(config: MobileConnectionConfig, id: string): Promise<void>;
  // Everything a bot can be given.
  skills(config: MobileConnectionConfig): Promise<BotSkill[]>;
  setSkill(config: MobileConnectionConfig, id: string, skillId: string, on: boolean): Promise<void>;
}

export interface TasksRepository {
  list(config: MobileConnectionConfig): Promise<Task[]>;
  get(config: MobileConnectionConfig, id: number): Promise<Task>;
  review(config: MobileConnectionConfig, id: number, input: ReviewTaskInput): Promise<Task>;
}

export interface ChatLibraryRepository {
  sessions(config: MobileConnectionConfig): Promise<ChatSessionRecord[]>;
  createSession(config: MobileConnectionConfig, input: NewChatSessionInput): Promise<ChatSessionRecord>;
  updateSession(config: MobileConnectionConfig, id: number, change: ChatSessionChange): Promise<void>;
  removeSession(config: MobileConnectionConfig, id: number): Promise<void>;
  // The checkout folder a repository-bound chat runs in; null when the project has none.
  repoPath(config: MobileConnectionConfig, projectId: number): Promise<string | null>;
  projects(config: MobileConnectionConfig): Promise<ChatProjectSummary[]>;
}

export interface ModelCatalogRepository {
  accounts(config: MobileConnectionConfig): Promise<BrandAccount[]>;
  models(config: MobileConnectionConfig, brand: string, accountId: string): Promise<ModelCatalog>;
}

// The paired server's accounts, read only (GET /accounts). Accounts are managed on the desktop.
export interface AccountsRepository {
  list(config: MobileConnectionConfig): Promise<AccountSummary[]>;
}

// The backend's built-in provider catalog (GET /accounts/providers, open to a paired device).
export interface ProvidersRepository {
  // Ids of the brands whose catalog kind is "api" (no CLI; the gateway runs their agents on its native loop).
  apiBrands(config: MobileConnectionConfig): Promise<string[]>;
}

export interface SkillsRepository {
  promptSkills(config: MobileConnectionConfig): Promise<PromptSkill[]>;
}

export interface ChatMessagesRepository {
  list(config: MobileConnectionConfig, sessionId: number, signal?: AbortSignal): Promise<WireItem[]>;
  snapshot(config: MobileConnectionConfig, sessionId: number): Promise<TranscriptSnapshot>;
  // Guarded append: rejected with TranscriptConflictError unless the stored head still matches `expected`.
  append(config: MobileConnectionConfig, sessionId: number, expected: TranscriptHead, items: WireItem[]): Promise<void>;
}

export interface HarnessEventsRepository {
  replay(config: MobileConnectionConfig, afterSeq: number, limit: number, signal?: AbortSignal): Promise<ReplayPage>;
}

export interface DeviceEnrollmentRepository {
  enroll(input: DeviceEnrollmentInput): Promise<MobileConnectionConfig>;
}

export interface ConnectionConfigStore {
  load(): Promise<MobileConnectionConfig | null>;
  save(config: MobileConnectionConfig): Promise<MobileConnectionConfig>;
  clear(): Promise<void>;
}

// Sır olmayan küçük tercihler için anahtar-değer deposu (masaüstündeki localStorage'ın karşılığı).
// Sırlar ConnectionConfigStore ile Keychain'de kalır, buraya girmez.
export interface KeyValueStore {
  get(key: string): Promise<string | null>;
  set(key: string, value: string): Promise<void>;
  remove(key: string): Promise<void>;
}

export interface ReplayCursorStore {
  loadCursor(sessionId: string): Promise<number>;
  saveCursor(sessionId: string, cursor: number): Promise<void>;
}

export interface ChatProjectsRepository {
  list(config: MobileConnectionConfig): Promise<ChatProject[]>;
  create(config: MobileConnectionConfig, input: ChatProjectInput): Promise<ChatProject>;
  update(config: MobileConnectionConfig, projectId: number, patch: ChatProjectPatch): Promise<ChatProject>;
  remove(config: MobileConnectionConfig, projectId: number): Promise<void>;
  sessions(config: MobileConnectionConfig, projectId: number): Promise<ProjectSession[]>;
  // A message was sent in one of the project's chats: moves it up the backend's recent-activity order.
  recordActivity(config: MobileConnectionConfig, projectId: number): Promise<void>;
}

export interface ProjectSourcesRepository {
  list(config: MobileConnectionConfig, projectId: number): Promise<ProjectSource[]>;
  get(config: MobileConnectionConfig, projectId: number, sourceId: number): Promise<ProjectSourceDetail>;
  addText(config: MobileConnectionConfig, projectId: number, input: { title: string; text: string }): Promise<ProjectSourceDetail>;
  addUrl(config: MobileConnectionConfig, projectId: number, url: string): Promise<ProjectSourceDetail>;
  refresh(config: MobileConnectionConfig, projectId: number, sourceId: number): Promise<ProjectSourceDetail>;
  remove(config: MobileConnectionConfig, projectId: number, sourceId: number): Promise<void>;
}

export interface ChatSearchRepository {
  search(config: MobileConnectionConfig, query: string, signal?: AbortSignal): Promise<ChatSearchHit[]>;
}

export interface VaultSearchRepository {
  // Null when the server cannot search the vault (no such route for this device, or the index is not ready): the
  // caller then simply shows no Vault section.
  search(config: MobileConnectionConfig, query: string, signal?: AbortSignal): Promise<VaultSearchResult | null>;
}

export interface NotesRepository {
  browse(config: MobileConnectionConfig, folder: string, signal?: AbortSignal): Promise<NoteEntry[]>;
  search(config: MobileConnectionConfig, query: string, signal?: AbortSignal): Promise<VaultSearchHit[]>;
  read(config: MobileConnectionConfig, path: string, signal?: AbortSignal): Promise<NoteText>;
  links(config: MobileConnectionConfig, path: string, signal?: AbortSignal): Promise<NoteLink[]>;
}

export interface MemoryRepository {
  list(config: MobileConnectionConfig, signal?: AbortSignal): Promise<MemoryFile[]>;
}

export interface AttachmentsRepository {
  capabilities(config: MobileConnectionConfig, target: AttachmentTarget): Promise<AttachmentCapabilities>;
  // Stores the file on the gateway; the returned metadata (with its id) is what a chat turn refers to.
  upload(config: MobileConnectionConfig, file: PickedFile, signal?: AbortSignal): Promise<AttachmentMetadata>;
  // Deletes uploaded files that were never sent (best effort); ones already part of a message are left alone.
  discard(config: MobileConnectionConfig, ids: string[]): Promise<void>;
}

// A gateway that owns automatic resume (VPS-3, /v1/meta chat.resume): its intents, through the backend proxy (device
// allowlist: GET the list, PUT enabled, DELETE). A device never sends the unattended permission.
export interface ServerResumesRepository {
  // Throws when the server cannot be reached or answers an error.
  list(config: MobileConnectionConfig): Promise<ServerResume[]>;
  // Never throws: the intent as it is now, or the refusal's code (status 0: unreachable).
  update(config: MobileConnectionConfig, limitTurnId: string, body: { enabled: boolean; revision: number }): Promise<ServerResumeAnswer>;
  cancel(config: MobileConnectionConfig, limitTurnId: string): Promise<ServerResumeAnswer>;
  // The gateway's turn listing (GET /v1/chat/turns): running and not yet acknowledged turns of the last 24 hours.
  turns(config: MobileConnectionConfig): Promise<ListedTurn[]>;
}

export interface ListedTurn {
  turnId: string;
  state: string;
  conversationId?: string;
  autoResume?: string;
  clientMessageId?: string;
  // How many approvals the turn waits on (0 for a finished turn).
  awaitingApproval: number;
}
