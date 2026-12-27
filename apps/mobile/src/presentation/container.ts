import { fetch as expoFetch } from 'expo/fetch';
import { createHttpChatTransport } from '../data/http-chat-transport.ts';
// Composition root: the one place that wires concrete data-layer
// implementations to application-layer use cases. Presentation hooks import
// from here, never from `src/data/*` directly - that's what keeps them
// swappable in tests without a DI framework.
import { createHttpChatLibraryRepository } from '../data/http-chat-library-repository.ts';
import { createHttpChatMessagesRepository } from '../data/http-chat-messages-repository.ts';
import { createHttpModelCatalogRepository } from '../data/http-model-catalog-repository.ts';
import { createHttpProvidersRepository } from '../data/http-providers-repository.ts';
import { createHttpAccountsRepository } from '../data/http-accounts-repository.ts';
import { createHttpChatProjectsRepository } from '../data/http-chat-projects-repository.ts';
import { createHttpChatSearchRepository } from '../data/http-chat-search-repository.ts';
import { createHttpVaultSearchRepository } from '../data/http-vault-search-repository.ts';
import { createHttpMemoryRepository, createHttpNotesRepository } from '../data/http-notes-repository.ts';
import { createHttpAttachmentsRepository } from '../data/http-attachments-repository.ts';
import { createHttpProjectSourcesRepository } from '../data/http-project-sources-repository.ts';
import { createHttpSkillsRepository } from '../data/http-skills-repository.ts';
import { createHttpAgentsRepository } from '../data/http-agents-repository.ts';
import { createHttpDeviceEnrollmentRepository } from '../data/http-device-enrollment-repository.ts';
import { createHttpHarnessEventsRepository } from '../data/http-harness-events-repository.ts';
import { createHttpSubagentsRepository } from '../data/http-subagents-repository.ts';
import { createFixtureRoomsRepository } from '../data/fixture-rooms-repository.ts';
import { createHttpTasksRepository } from '../data/http-tasks-repository.ts';
import { createAsyncKeyValueStore } from '../data/async-key-value-store.ts';
import { createSecureConnectionStore } from '../data/secure-connection-store.ts';
import { createLoadChatHistoryUseCase } from '../application/load-chat-history.ts';
import { createLoadControlListUseCase } from '../application/load-control-list.ts';
import { createHttpServerResumesRepository } from '../data/http-server-resumes-repository.ts';
import { fetchGatewayMeta } from '../data/http-gateway-meta-repository.ts';
import { createServerResumeCapability } from '../application/server-resume-capability.ts';
import { createPairDeviceUseCase } from '../application/pair-device.ts';
import { bindPlanModeStorage } from '../application/chat-plan-mode.ts';
import { bindSubagentNoticeStorage } from '../application/subagent-notices-seen.ts';

const chatMessages = createHttpChatMessagesRepository();
const connectionStore = createSecureConnectionStore();
const harnessEvents = createHttpHarnessEventsRepository();
const agentsRepository = createHttpAgentsRepository();
const tasksRepository = createHttpTasksRepository();
const preferences = createAsyncKeyValueStore();
bindPlanModeStorage(preferences);
void bindSubagentNoticeStorage(preferences);

export const chatTransport = createHttpChatTransport({ fetcher: expoFetch });

// Whether the paired server's gateway owns automatic resume (chat.resume in its meta); fed by the compatibility check.
export const serverResumeCapability = createServerResumeCapability({ fetchMeta: (config) => fetchGatewayMeta(config) });

export const container = {
  chatLibrary: createHttpChatLibraryRepository(),
  agents: agentsRepository,
  skills: createHttpSkillsRepository(),
  chatProjects: createHttpChatProjectsRepository(),
  projectSources: createHttpProjectSourcesRepository(),
  chatSearch: createHttpChatSearchRepository(),
  vaultSearch: createHttpVaultSearchRepository(),
  notes: createHttpNotesRepository(),
  memory: createHttpMemoryRepository(),
  attachments: createHttpAttachmentsRepository(),
  modelCatalog: createHttpModelCatalogRepository(),
  providers: createHttpProvidersRepository(),
  accounts: createHttpAccountsRepository(),
  chatMessages,
  loadChatHistory: createLoadChatHistoryUseCase(chatMessages),
  chatTransport,
  serverResumes: createHttpServerResumesRepository(),
  connectionStore,
  preferences,
  harnessEvents,
  tasksRepository,
  subagents: createHttpSubagentsRepository(),
  // Fixture until the device allowlist lets a paired phone read rooms; swap for createHttpRoomsRepository() then.
  rooms: createFixtureRoomsRepository(),
  pairDevice: createPairDeviceUseCase(createHttpDeviceEnrollmentRepository(), connectionStore),
  loadControlList: createLoadControlListUseCase(agentsRepository, tasksRepository),
};
