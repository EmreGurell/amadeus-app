import type { ApprovalMode } from "@/lib/api";
import { listen, type UnlistenFn } from "@tauri-apps/api/event";
import type { ChatTarget } from "@/components/app/model-picker";

export interface QuickChatEventPayload {
  text: string;
  target: ChatTarget;
  liveVoice?: boolean;
  approvalMode?: ApprovalMode;
}

export interface QuickChatSubmissionHandlerRef {
  current: (payload: QuickChatEventPayload) => void;
}

function isQuickChatPayload(value: unknown): value is QuickChatEventPayload {
  if (typeof value !== "object" || value === null) return false;
  const candidate = value as Record<string, unknown>;
  if (typeof candidate.text !== "string") return false;
  if (candidate.approvalMode !== undefined && !["ask", "auto_risky", "full_auto"].includes(candidate.approvalMode as string)) return false;
  if (candidate.liveVoice !== undefined && typeof candidate.liveVoice !== "boolean") return false;
  if (candidate.text.trim() === "" && candidate.liveVoice !== true) return false;
  if (typeof candidate.target !== "object" || candidate.target === null) return false;
  const target = candidate.target as Record<string, unknown>;
  return target.kind === "agent"
    // A native agent's effort (H3.6d) is a string when there is one.
    ? typeof target.agent === "object" && target.agent !== null && (target.effort === undefined || typeof target.effort === "string")
    : target.kind === "brand" && typeof target.brand === "string";
}

export async function runQuickChatSettingsHandoff(
  hideQuickChat: () => Promise<unknown>,
  openSettings: () => void,
): Promise<void> {
  await hideQuickChat();
  openSettings();
}

export async function listenForQuickChatEvents(
  onSubmissionRef: QuickChatSubmissionHandlerRef,
  onOpenSettings: () => void,
): Promise<() => void> {
  const unlisten: UnlistenFn[] = [];
  try {
    unlisten.push(await listen<QuickChatEventPayload>("quick-chat-submit", (event) => {
      if (isQuickChatPayload(event.payload)) onSubmissionRef.current(event.payload);
    }));
    unlisten.push(await listen("quick-chat-open-settings", onOpenSettings));
  } catch (error) {
    for (const stop of unlisten) stop();
    throw error;
  }
  return () => { for (const stop of unlisten) stop(); };
}
