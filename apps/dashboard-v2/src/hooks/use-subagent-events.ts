import { useCallback, useEffect, useRef, useState } from "react";
import { apiJsonWithTimeout } from "@/lib/api";
import type { TranscriptItem } from "@/lib/transcript";
import { approvalPartFields } from "@amadeus/chat-core/approval-parts";
import { subagentDelivery } from "@amadeus/chat-core/subagent-delivery";
import { t, tServer } from "@amadeus/chat-core/i18n";

const ACTIVE_POLL_MS = 2_000;
const RETRY_POLL_MS = 5_000;
const INACTIVE_EMPTY_POLL_MS = 20_000;
const INACTIVE_RETRY_DELAYS_MS = [5_000, 15_000, 60_000];
const REQUEST_TIMEOUT_MS = 8_000;
const EVENT_BATCH_LIMIT = 200;

export interface HarnessEvent {
  event_id: string;
  session_id: string;
  seq: number;
  type: string;
  turn_id?: string;
  item_id?: string;
  payload: unknown;
  created_at: string;
}

interface HarnessEventsResponse {
  events: HarnessEvent[];
}

interface EventCursor {
  sessionID: string;
  afterSeq: number;
  events: HarnessEvent[];
}

interface EventSnapshot {
  sessionID: string;
  status: "loading" | "ready" | "unavailable";
  hasEvents: boolean;
  events: HarnessEvent[];
  items: TranscriptItem[];
}

function asRecord(value: unknown): Record<string, unknown> | null {
  return value !== null && typeof value === "object" && !Array.isArray(value)
    ? value as Record<string, unknown> : null;
}

function payloadText(value: unknown): string {
  if (typeof value === "string") return tServer(value);
  if (value === undefined || value === null) return "";
  try {
    return JSON.stringify(value) ?? String(value);
  } catch {
    return String(value);
  }
}

function shortText(value: string, limit = 480): string {
  const trimmed = value.trim();
  if (trimmed.length <= limit) return trimmed;
  return `${trimmed.slice(0, limit - 1).trimEnd()}…`;
}

function roomToolMessage(input: unknown): string {
  const message = asRecord(input)?.message;
  return typeof message === "string" ? shortText(message, 160) : "";
}

// The room post tool is SendMessage since H1.2; older sessions recorded post_to_room.
export function isRoomPostTool(tool: string): boolean {
  const name = tool.toLowerCase();
  return name.includes("post_to_room") || name === "sendmessage" || name === "mcp__amadeus__sendmessage";
}

export function harnessEventsToItems(events: HarnessEvent[]): TranscriptItem[] {
  const items: TranscriptItem[] = [];
  const toolIndexes = new Map<string, number>();
  const itemIndexes = new Map<string, number>();
  const approvalIndexes = new Map<string, number>();

  for (const event of [...events].sort((left, right) => left.seq - right.seq)) {
    const payload = asRecord(event.payload) ?? {};
    const id = `${event.seq}:${event.event_id}`;
    switch (event.type) {
      case "user.message": {
        const text = typeof payload.content === "string" ? payload.content
          : typeof payload.text === "string" ? payload.text : "";
        if (text.trim()) items.push({ id, kind: "user", text: shortText(text) });
        break;
      }
      case "assistant.message": {
        const text = typeof payload.content === "string" ? payload.content
          : typeof payload.text === "string" ? payload.text : "";
        if (text) items.push({ id, kind: "text", text });
        break;
      }
      case "tool.called": {
        const tool = typeof payload.tool === "string" ? payload.tool : "Tool";
        const callId = typeof payload.call_id === "string" ? payload.call_id : "";
        if (isRoomPostTool(tool)) {
          const message = roomToolMessage(payload.input);
          items.push({ id, kind: "fast_warning", text: t("Odaya yazdı{part}", { part: message ? `: ${message}` : "" }) });
          break;
        }
        const item: TranscriptItem = {
          id, kind: "tool", tool, callId: callId || undefined, input: payload.input, completed: false,
        };
        const index = items.push(item) - 1;
        if (callId) toolIndexes.set(callId, index);
        if (event.item_id) itemIndexes.set(event.item_id, index);
        break;
      }
      case "tool.completed": {
        const callId = typeof payload.call_id === "string" ? payload.call_id : "";
        const index = (callId ? toolIndexes.get(callId) : undefined)
          ?? (event.item_id ? itemIndexes.get(event.item_id) : undefined);
        if (index === undefined) break;
        const current = items[index];
        if (!current || current.kind !== "tool") break;
        items[index] = {
          ...current,
          output: payloadText(payload.output),
          completed: true,
          isError: payload.is_error === true,
        };
        if (callId) toolIndexes.delete(callId);
        if (event.item_id) itemIndexes.delete(event.item_id);
        break;
      }
      case "approval.asked": {
        const approvalId = typeof payload.approval_id === "string" ? payload.approval_id : event.item_id;
        const item: TranscriptItem = {
          id,
          kind: "approval",
          approvalId: approvalId || undefined,
          tool: typeof payload.tool === "string" ? payload.tool : undefined,
          input: payload.input,
          risk: typeof payload.risk === "string" ? payload.risk : undefined,
          summary: typeof payload.summary === "string" ? payload.summary : undefined,
          signatures: Array.isArray(payload.signatures)
            ? payload.signatures.filter((signature): signature is string => typeof signature === "string")
            : undefined,
          onceOnly: typeof payload.once_only === "boolean" ? payload.once_only : undefined,
          ...approvalPartFields(payload),
        };
        const index = items.push(item) - 1;
        if (approvalId) approvalIndexes.set(approvalId, index);
        break;
      }
      case "approval.decided": {
        const approvalId = event.item_id
          || (typeof payload.approval_id === "string" ? payload.approval_id : "");
        const index = approvalIndexes.get(approvalId);
        const current = index === undefined ? undefined : items[index];
        if (index === undefined || !current || current.kind !== "approval") break;
        const decision = payload.decision;
        const resolvedDecision = decision === "once" || decision === "session"
          || decision === "always" || decision === "deny"
          ? decision : "canceled";
        items[index] = { ...current, decision: resolvedDecision };
        break;
      }
      case "turn.interrupted":
        items.push({ id, kind: "fast_warning", text: t("Durduruldu") });
        break;
      case "turn.completed": {
        const item: TranscriptItem = { id, kind: "done" };
        if (typeof payload.cost_usd === "number") item.costUsd = payload.cost_usd;
        if (typeof payload.input_tokens === "number") item.inputTokens = payload.input_tokens;
        if (typeof payload.output_tokens === "number") item.outputTokens = payload.output_tokens;
        items.push(item);
        break;
      }
      case "turn.failed":
        items.push({ id, kind: "error", text: typeof payload.message === "string" ? payload.message : t("Tur başarısız oldu") });
        break;
      case "turn.waiting":
        items.push({ id, kind: "fast_warning", text: t("Hesap bekleniyor") });
        break;
      // What it handed to the person (H7.3e-1); a damaged one, or one that is there already, is none.
      case "user_notice":
      case "user_file":
      case "user_artifact": {
        const item = subagentDelivery(event, id, items);
        if (item) items.push(item);
        break;
      }
      default:
        break;
    }
  }
  return items;
}

export function useSubagentEvents(sessionID: string | null, working: boolean) {
  const [snapshot, setSnapshot] = useState<EventSnapshot>({
    sessionID: "", status: "loading", hasEvents: false, events: [], items: [],
  });
  const [refreshVersion, setRefreshVersion] = useState(0);
  const cursor = useRef<EventCursor>({ sessionID: "", afterSeq: 0, events: [] });
  const refresh = useCallback(() => setRefreshVersion((version) => version + 1), []);

  useEffect(() => {
    if (!sessionID) {
      cursor.current = { sessionID: "", afterSeq: 0, events: [] };
      setSnapshot({ sessionID: "", status: "loading", hasEvents: false, events: [], items: [] });
      return;
    }
    if (cursor.current.sessionID !== sessionID) {
      cursor.current = { sessionID, afterSeq: 0, events: [] };
      setSnapshot({ sessionID, status: "loading", hasEvents: false, events: [], items: [] });
    }

    let live = true;
    let requestInFlight = false;
    let focusRequested = false;
    let inactiveRetryIndex = 0;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let controller: AbortController | undefined;
    const schedule = (delay: number) => {
      if (live) timer = setTimeout(() => { void poll(); }, delay);
    };
    const poll = async () => {
      if (!live || requestInFlight) return;
      requestInFlight = true;
      const requestController = new AbortController();
      controller = requestController;
      try {
        const path = `/v1/harness/events?session_id=${encodeURIComponent(sessionID)}`
          + `&after_seq=${cursor.current.afterSeq}&limit=${EVENT_BATCH_LIMIT}`;
        const result = await apiJsonWithTimeout<HarnessEventsResponse>(
          "gateway", "GET", path, undefined, REQUEST_TIMEOUT_MS, requestController.signal,
        );
        if (!live) return;
        const bySeq = new Map(cursor.current.events.map((event) => [event.seq, event]));
        for (const event of result.events ?? []) {
          cursor.current.afterSeq = Math.max(cursor.current.afterSeq, event.seq);
          bySeq.set(event.seq, event);
        }
        cursor.current.events = [...bySeq.values()].sort((left, right) => left.seq - right.seq);
        const hasEvents = cursor.current.events.length > 0;
        setSnapshot({ sessionID, status: "ready", hasEvents, events: cursor.current.events,
          items: harnessEventsToItems(cursor.current.events) });
        inactiveRetryIndex = 0;
        if (focusRequested) {
          focusRequested = false;
          schedule(0);
        } else if ((result.events?.length ?? 0) >= EVENT_BATCH_LIMIT) {
          schedule(0);
        } else if (working) {
          schedule(ACTIVE_POLL_MS);
        } else if (!hasEvents) {
          schedule(INACTIVE_EMPTY_POLL_MS);
        }
      } catch (error) {
        if (live && !requestController.signal.aborted) {
          console.warn("Yardımcı bot oturum olayları alınamadı:", error);
          setSnapshot({ sessionID, status: "unavailable", hasEvents: cursor.current.events.length > 0,
            events: cursor.current.events,
            items: cursor.current.events.length ? harnessEventsToItems(cursor.current.events) : [] });
          if (focusRequested) {
            focusRequested = false;
            schedule(0);
          } else if (working) {
            schedule(RETRY_POLL_MS);
          } else if (inactiveRetryIndex < INACTIVE_RETRY_DELAYS_MS.length) {
            schedule(INACTIVE_RETRY_DELAYS_MS[inactiveRetryIndex]);
            inactiveRetryIndex += 1;
          }
        }
      } finally {
        requestInFlight = false;
        controller = undefined;
        if (live && focusRequested && !timer) {
          focusRequested = false;
          schedule(0);
        }
      }
    };
    const onFocus = () => {
      inactiveRetryIndex = 0;
      if (requestInFlight) {
        focusRequested = true;
        return;
      }
      if (timer !== undefined) clearTimeout(timer);
      timer = undefined;
      void poll();
    };

    window.addEventListener("focus", onFocus);
    void poll();
    return () => {
      live = false;
      window.removeEventListener("focus", onFocus);
      if (timer !== undefined) clearTimeout(timer);
      controller?.abort();
    };
  }, [refreshVersion, sessionID, working]);

  if (!sessionID) return { status: "loading" as const, hasEvents: false, events: [], items: [], refresh };
  return snapshot.sessionID === sessionID
    ? { status: snapshot.status, hasEvents: snapshot.hasEvents, events: snapshot.events, items: snapshot.items, refresh }
    : { status: "loading" as const, hasEvents: false, events: [], items: [], refresh };
}
