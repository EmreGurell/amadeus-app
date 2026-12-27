import type { ConnectionState, HarnessEvent, MobileConnectionConfig } from '../domain/entities.ts';
import type { HarnessEventsRepository, ReplayCursorStore } from '../domain/repositories.ts';

interface ReplaySessionOptions {
  events: HarnessEventsRepository;
  cursors: ReplayCursorStore;
  onEvents: (events: HarnessEvent[]) => void | Promise<void>;
  onState: (state: ConnectionState, detail?: string) => void;
}

const IDLE_POLL_MS = 1_000;
const MAX_RETRY_MS = 15_000;

// Application-layer use case: keeps one harness session's event log
// durably in sync with the server, independent of how the presentation
// layer renders it. Was `ReplaySupervisor` pre-Clean-Architecture - same
// state machine, now depending on repository ports instead of a raw
// `fetch` injection.
export class ReplaySession {
  private readonly options: ReplaySessionOptions;
  private config: MobileConnectionConfig | null = null;
  private controller: AbortController | null = null;
  private timer: ReturnType<typeof setTimeout> | null = null;
  private generation = 0;
  private retryMs = IDLE_POLL_MS;

  constructor(options: ReplaySessionOptions) {
    this.options = options;
  }

  async connect(config: MobileConnectionConfig): Promise<void> {
    this.stopCurrent();
    this.config = config;
    const generation = ++this.generation;
    const cursor = await this.options.cursors.loadCursor(config.sessionId);
    if (generation !== this.generation) return;
    this.retryMs = IDLE_POLL_MS;
    this.options.onState('connecting');
    void this.pull(generation, cursor);
  }

  foreground(): void {
    if (!this.config) return;
    const config = this.config;
    this.stopCurrent();
    this.config = config;
    const generation = ++this.generation;
    void this.options.cursors.loadCursor(config.sessionId).then((cursor) => {
      if (generation === this.generation) void this.pull(generation, cursor);
    });
  }

  stop(notify = true): void {
    this.stopCurrent();
    this.config = null;
    this.generation += 1;
    if (notify) this.options.onState('stopped');
  }

  private async pull(generation: number, cursor: number): Promise<void> {
    const config = this.config;
    if (!config || generation !== this.generation) return;
    this.controller = new AbortController();
    try {
      const page = await this.options.events.replay(config, cursor, 200, this.controller.signal);
      if (generation !== this.generation) return;
      await this.options.onEvents(page.events);
      if (generation !== this.generation) return;
      await this.options.cursors.saveCursor(config.sessionId, page.nextAfterSeq);
      this.retryMs = IDLE_POLL_MS;
      this.options.onState('online');
      this.schedule(generation, page.nextAfterSeq, page.hasMore ? 0 : IDLE_POLL_MS);
    } catch (error) {
      if (generation !== this.generation || isAbort(error)) return;
      this.options.onState('retrying', error instanceof Error ? error.message : 'Bağlantı kurulamadı');
      this.schedule(generation, cursor, this.retryMs);
      this.retryMs = Math.min(this.retryMs * 2, MAX_RETRY_MS);
    }
  }

  private schedule(generation: number, cursor: number, delay: number): void {
    this.timer = setTimeout(() => void this.pull(generation, cursor), delay);
  }

  private stopCurrent(): void {
    this.controller?.abort();
    this.controller = null;
    if (this.timer) clearTimeout(this.timer);
    this.timer = null;
  }
}

function isAbort(error: unknown): boolean {
  return error instanceof Error && error.name === 'AbortError';
}
