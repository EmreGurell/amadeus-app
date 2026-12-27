import { useCallback, useEffect, useRef, useState } from "react";
import { apiJsonWithTimeout } from "@/lib/api";
import { parseSubagentNotice, type SubagentNotice } from "@amadeus/chat-core/subagent-delivery";
import { parseBoardTasks, sameBoard, type BoardTask } from "@amadeus/chat-core/board-tasks";
import { parseSubagentUsage, type SubagentUsage } from "@/lib/subagent-usage";
import { parseSubagentWorkspace, type SubagentWorkspace } from "@/lib/subagent-workspace";
import { t } from "@amadeus/chat-core/i18n";

const ACTIVE_POLL_MS = 3_000;
const IDLE_POLL_MS = 20_000;
const REQUEST_TIMEOUT_MS = 8_000;

export interface ChatSubagent {
  agent_id: string;
  session_id: string;
  task: string;
  state: "working" | "done" | "failed" | "left";
  awaiting_approval: boolean;
  active_turn_id?: string;
  queued_turn_id?: string;
  joined_at: string;
  left_at?: string;
  turn_started_at?: string;
  last_activity_at?: string;
  last_message: string;
  queued: ChatSubagentQueuedCommand[];
  approvals?: ChatSubagentApproval[];
  // The last thing it handed to the person (H7.3e-1): that there is one and of which kind, never what it says.
  last_notice?: SubagentNotice;
  // What its turns spent (H6.1e); absent while the gateway has counted none.
  usage?: SubagentUsage;
  // Its isolated copy (H6.2b); absent when it works in the shared checkout.
  workspace?: SubagentWorkspace;
  // It has a page open in a browser of its own (H9.1f).
  browser?: boolean;
  // It uses, or a moment ago used, an app of this Mac (H9.1j).
  computer?: boolean;
}

export interface ChatSubagentApproval {
  id: string;
  tool: string;
  summary: string;
  created_at: string;
}

export interface ChatSubagentQueuedCommand {
  command_id: string;
  kind: "steer" | "start";
  prompt: string;
  created_at: string;
}

export interface ChatSubagentsRoom {
  id: string;
  workdir?: string;
  status: string;
  created_at: string;
}

export interface ChatSubagentsResponse {
  room: ChatSubagentsRoom | null;
  root_agent_id: string;
  delivered_seq: number;
  pending: ChatPendingRoomMessage[];
  subagents: ChatSubagent[];
  // All sub-agents together, and when the first counted turn was written (H6.1e). Turns before that are not counted.
  subagents_usage_total?: SubagentUsage | null;
  usage_since?: string | null;
  // The chat's shared task board (H6.2d); absent when it has no task.
  tasks?: BoardTask[];
}

export interface ChatPendingRoomMessage {
  seq: number;
  agent_id: string;
  content: string;
  mentions_root: boolean;
  created_at: string;
  truncated?: boolean;
}

export interface SubagentQueryStatus {
  loading: boolean;
  error: string | null;
  lastSuccessAt: number | null;
}

export interface UseSubagentsResult extends SubagentQueryStatus {
  data: ChatSubagentsResponse;
  refresh: () => void;
}

const EMPTY_RESPONSE: ChatSubagentsResponse = {
  room: null, root_agent_id: "", delivered_seq: 0, pending: [], subagents: [],
};

// The same board again keeps the old list, so the rows keep their identity; no tasks leaves the field out.
function boardOf(tasks: BoardTask[], before: BoardTask[] | undefined): { tasks?: BoardTask[] } {
  if (tasks.length === 0) return {};
  return { tasks: before && sameBoard(before, tasks) ? before : tasks };
}

function hasWorkingAgent(response: ChatSubagentsResponse): boolean {
  return response.subagents.some((subagent) => subagent.state === "working" || subagent.awaiting_approval);
}

export function useSubagents({ cliSessionId, heartbeatSessionId, turnActive }: {
  agentId: string | null;
  agentBrand: string | null;
  cliSessionId: string | null;
  heartbeatSessionId: string | null;
  turnActive: boolean;
}): UseSubagentsResult {
  const lookup = cliSessionId
    ? `?cli_session_id=${encodeURIComponent(cliSessionId)}`
    : heartbeatSessionId ? `?session_id=${encodeURIComponent(heartbeatSessionId)}` : "";
  // The gateway resolves membership from the session, even if the catalog failed
  // to load or the main agent has since been removed.
  const identity = lookup;
  const [snapshot, setSnapshot] = useState<SubagentQueryStatus & { identity: string; response: ChatSubagentsResponse }>(
    { identity: "", response: EMPTY_RESPONSE, loading: false, error: null, lastSuccessAt: null },
  );
  const snapshotRef = useRef(snapshot);
  snapshotRef.current = snapshot;
  const [refreshVersion, setRefreshVersion] = useState(0);
  const refresh = useCallback(() => setRefreshVersion((version) => version + 1), []);

  useEffect(() => {
    if (!identity) {
      setSnapshot({ identity: "", response: EMPTY_RESPONSE, loading: false, error: null, lastSuccessAt: null });
      return;
    }

    let live = true;
    let requestInFlight = false;
    let focusRequested = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let controller: AbortController | undefined;
    let currentResponse = snapshotRef.current.identity === identity
      ? snapshotRef.current.response : EMPTY_RESPONSE;
    const path = `/v1/chat/subagents${lookup}`;

    const schedule = (delay: number) => {
      if (!live) return;
      timer = setTimeout(() => { void poll(); }, delay);
    };

    const poll = async () => {
      if (!live || requestInFlight) return;
      requestInFlight = true;
      setSnapshot((current) => current.identity === identity
        ? { ...current, loading: true }
        : { identity, response: EMPTY_RESPONSE, loading: true, error: null, lastSuccessAt: null });
      const requestController = new AbortController();
      controller = requestController;
      try {
        const next = await apiJsonWithTimeout<ChatSubagentsResponse>(
          "gateway", "GET", path, undefined, REQUEST_TIMEOUT_MS, requestController.signal,
        );
        if (live) {
          currentResponse = {
            room: next.room ?? null,
            root_agent_id: typeof next.root_agent_id === "string" ? next.root_agent_id : "",
            delivered_seq: Number.isInteger(next.delivered_seq) ? next.delivered_seq : 0,
            pending: Array.isArray(next.pending) ? next.pending : [],
            subagents: Array.isArray(next.subagents) ? next.subagents.map((subagent) => ({
              ...subagent,
              awaiting_approval: subagent.awaiting_approval === true,
              browser: subagent.browser === true,
              queued: Array.isArray(subagent.queued) ? subagent.queued : [],
              approvals: Array.isArray(subagent.approvals) ? subagent.approvals : [],
              last_notice: parseSubagentNotice(subagent.last_notice),
              usage: parseSubagentUsage(subagent.usage),
              workspace: parseSubagentWorkspace(subagent.workspace),
            })) : [],
            subagents_usage_total: parseSubagentUsage(next.subagents_usage_total) ?? null,
            usage_since: typeof next.usage_since === "string" ? next.usage_since : null,
            ...boardOf(parseBoardTasks(next.tasks), currentResponse.tasks),
          };
          setSnapshot({ identity, response: currentResponse, loading: false, error: null, lastSuccessAt: Date.now() });
        }
      } catch (error) {
        if (live && !requestController.signal.aborted) {
          console.warn("Yardımcı bot durumu alınamadı:", error);
          setSnapshot((current) => ({ ...current, loading: false,
            error: error instanceof Error ? error.message : t("Yardımcı bot durumu alınamadı") }));
        }
      } finally {
        requestInFlight = false;
        controller = undefined;
        if (live) {
          if (focusRequested) {
            focusRequested = false;
            schedule(0);
          } else {
            schedule(turnActive || hasWorkingAgent(currentResponse) ? ACTIVE_POLL_MS : IDLE_POLL_MS);
          }
        }
      }
    };

    const onFocus = () => {
      if (turnActive || hasWorkingAgent(currentResponse)) return;
      if (requestInFlight) {
        focusRequested = true;
        return;
      }
      if (timer !== undefined) clearTimeout(timer);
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
  }, [identity, lookup, refreshVersion, turnActive]);

  return {
    data: snapshot.identity === identity ? snapshot.response : EMPTY_RESPONSE,
    loading: snapshot.identity === identity ? snapshot.loading : Boolean(identity),
    error: snapshot.identity === identity ? snapshot.error : null,
    lastSuccessAt: snapshot.identity === identity ? snapshot.lastSuccessAt : null,
    refresh,
  };
}
