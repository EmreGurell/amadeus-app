export interface ChangeStreamEvent {
  cursor: number;
  collection: string;
  entityId: string;
  kind: "created" | "updated" | "deleted" | "delivered";
  // When it happened, by the backend's clock.
  at?: string;
}

export interface ChangeStreamHandle {
  done: Promise<void>;
  cancel: () => Promise<void>;
}

export type ChangeStreamApi = (
  service: "backend",
  method: "GET",
  path: string,
  body: undefined,
  onLine: (line: string) => void,
) => ChangeStreamHandle;

export type ParsedChangeStreamLine =
  | { type: "ready" | "reset"; cursor: number }
  | { type: "change"; change: ChangeStreamEvent };

type SseEventName = "change" | "ready" | "reset" | "unknown" | null;

export interface ChangeStreamOptions {
  collections: readonly string[];
  onRefresh: () => void;
  onChange: (event: ChangeStreamEvent, refresh: () => void) => void;
}

const REFRESH_DEBOUNCE_MS = 180;
const RECONNECT_MIN_MS = 1_000;
const RECONNECT_MAX_MS = 30_000;
const CHANGE_KINDS = new Set(["created", "updated", "deleted", "delivered"]);

function isCursor(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}

function readEventName(line: string): SseEventName | undefined {
  if (!line.startsWith("event:")) return undefined;
  const value = line.slice("event:".length).trim();
  if (value === "change" || value === "ready" || value === "reset") return value;
  return "unknown";
}

export function parseChangeStreamLine(line: string, eventName: SseEventName = null): ParsedChangeStreamLine | null {
  if (!line.startsWith("data:")) return null;
  let payload: unknown;
  try {
    payload = JSON.parse(line.slice("data:".length).trim());
  } catch {
    return null;
  }
  if (!isRecord(payload)) return null;
  if (isCursor(payload.cursor)) {
    if (eventName === "unknown" || eventName === "change") return null;
    return { type: eventName === "reset" ? "reset" : "ready", cursor: payload.cursor };
  }
  if (eventName === "unknown" || eventName === "ready" || eventName === "reset") return null;
  if (!isCursor(payload.id) || typeof payload.collection !== "string"
    || typeof payload.entity_id !== "string" || !CHANGE_KINDS.has(String(payload.kind))) return null;
  return {
    type: "change",
    change: {
      cursor: payload.id,
      collection: payload.collection,
      entityId: payload.entity_id,
      kind: payload.kind as ChangeStreamEvent["kind"],
      ...(typeof payload.created_at === "string" ? { at: payload.created_at } : {}),
    },
  };
}

class ChangeStreamSubscription {
  private readonly apiStream: ChangeStreamApi;
  private readonly collections: Set<string>;
  private readonly onRefresh: () => void;
  private readonly onChange: ChangeStreamOptions["onChange"];
  private disposed = false;
  private cursor: number | null = null;
  private eventName: SseEventName = null;
  private stream: ChangeStreamHandle | null = null;
  private refreshTimer: ReturnType<typeof setTimeout> | null = null;
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private reconnectDelayMs = RECONNECT_MIN_MS;

  constructor(apiStream: ChangeStreamApi, options: ChangeStreamOptions) {
    this.apiStream = apiStream;
    this.collections = new Set(options.collections);
    this.onRefresh = options.onRefresh;
    this.onChange = options.onChange;
  }

  start(): void {
    this.connect();
  }

  stop(): void {
    this.disposed = true;
    if (this.refreshTimer !== null) clearTimeout(this.refreshTimer);
    if (this.reconnectTimer !== null) clearTimeout(this.reconnectTimer);
    const active = this.stream;
    this.stream = null;
    if (active) void active.cancel().catch((error: unknown) => {
      console.warn("Değişiklik akışı kapatılamadı:", error);
    });
  }

  private queueRefresh(): void {
    if (this.disposed) return;
    if (this.refreshTimer !== null) clearTimeout(this.refreshTimer);
    this.refreshTimer = setTimeout(() => {
      this.refreshTimer = null;
      if (!this.disposed) this.onRefresh();
    }, REFRESH_DEBOUNCE_MS);
  }

  private receiveLine(line: string): void {
    const eventName = readEventName(line);
    if (eventName !== undefined) {
      this.eventName = eventName;
      return;
    }
    if (this.disposed) return;
    const message = parseChangeStreamLine(line, this.eventName);
    if (line.startsWith("data:")) this.eventName = null;
    if (!message) return;
    this.cursor = message.type === "change" ? message.change.cursor : message.cursor;
    if (message.type !== "change") {
      this.reconnectDelayMs = RECONNECT_MIN_MS;
      this.queueRefresh();
      return;
    }
    if (this.collections.has(message.change.collection)) {
      this.onChange(message.change, () => this.queueRefresh());
    }
  }

  private scheduleReconnect(): void {
    if (this.disposed || this.reconnectTimer !== null) return;
    const delay = this.reconnectDelayMs;
    this.reconnectDelayMs = Math.min(delay * 2, RECONNECT_MAX_MS);
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      this.connect();
    }, delay);
  }

  private handleEnd(stream: ChangeStreamHandle): void {
    if (this.stream === stream) this.stream = null;
    this.scheduleReconnect();
  }

  private connect(): void {
    if (this.disposed) return;
    const path = this.cursor === null ? "/events/stream" : `/events/stream?cursor=${this.cursor}`;
    try {
      const current = this.apiStream("backend", "GET", path, undefined, (line) => this.receiveLine(line));
      this.stream = current;
      void current.done.then(() => this.handleEnd(current), () => this.handleEnd(current));
    } catch (error) {
      console.warn("Değişiklik akışı açılamadı:", error);
      this.scheduleReconnect();
    }
  }
}

export function subscribeToChangeStream(
  apiStream: ChangeStreamApi,
  options: ChangeStreamOptions,
): () => void {
  const subscription = new ChangeStreamSubscription(apiStream, options);
  subscription.start();
  return () => subscription.stop();
}
