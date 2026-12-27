import { forkAnchorOf, type TranscriptItem } from "@/lib/transcript";

// What a branch's first turn tells the gateway on top of the rebuilt context (H2.8c): the parent chat's provider
// session, the point in it the branch starts from, and the user's own message with only its own attachments. The
// gateway branches the real Claude or Codex session, or a native chat's conversation (H3.2b), when it can and
// otherwise runs the rebuilt prompt as before, so this is only ever an offer.
export interface ChatForkRequest {
  cli_session_id: string;
  anchor: string;
  prompt: string;
  attachments?: string[];
}

interface ForkParent {
  brand: string | null;
  cli_session_id: string | null;
}

// The CLIs whose own session a branch can start from at a given turn: Claude (--resume-session-at) and Codex
// (app-server thread/fork, N45). Their turns' done events carry the anchor.
const FORK_BRANDS = new Set(["claude", "codex"]);

// Whether a chat's provider session id names a conversation the gateway keeps. A chat with a local model has one since
// H3.6o; before that, and on a gateway without the native loop, the desktop makes one up for the row
// (local-ollama-<uuid>) and sends the history with every message.
const MADE_UP_ID = "local-ollama-";
export const madeUpSessionId = () => `${MADE_UP_ID}${crypto.randomUUID()}`;
export function gatewayKeepsChat(cliSessionId: string | null | undefined): boolean {
  return Boolean(cliSessionId) && !cliSessionId!.startsWith(MADE_UP_ID);
}

// A native main chat's anchor (H3.2b): the gateway's id of the turn (turnregistry.NewTurnID), on the done events of
// an agent of an API brand (OpenRouter, DeepSeek, ...) or a local model. Only that shape is offered for a brand without a CLI, so a
// stray anchor of another kind never makes a branch request; the gateway checks it again and falls back to the
// rebuilt context whenever the branch cannot be real.
const NATIVE_FORK_ANCHOR = /^turn-ap-(?:[0-9a-f]{16}|[0-9]{1,20})$/;

// The anchor a branch after items can start from, when the parent is a Claude or Codex chat, or a native agent chat,
// with a provider session of its own. The branch point is the end of items: for an edited message, the turn before
// it; for "branch here", the answer's own turn. Nothing before the first message (an edited first message) means no
// point. A native chat's turns from before H3.2b have no anchor: their branches stay rebuilt.
export function forkAnchorFor(parent: ForkParent | null | undefined, items: TranscriptItem[]): string | undefined {
  if (!parent?.brand || !gatewayKeepsChat(parent.cli_session_id)) return undefined;
  const cli = parent.cli_session_id;
  if (!cli || cli.startsWith("routine-result:") || cli.startsWith("reserved:")) return undefined;
  const anchor = forkAnchorOf(items);
  if (FORK_BRANDS.has(parent.brand)) return anchor;
  return anchor && NATIVE_FORK_ANCHOR.test(anchor) ? anchor : undefined;
}

export function chatForkRequest(parent: ForkParent | null | undefined, items: TranscriptItem[], prompt: string,
  attachmentIds: string[]): ChatForkRequest | null {
  const anchor = forkAnchorFor(parent, items);
  if (!anchor || !prompt.trim() || !parent?.cli_session_id) return null;
  return { cli_session_id: parent.cli_session_id, anchor, prompt,
    ...(attachmentIds.length ? { attachments: attachmentIds } : {}) };
}

// Whether a branch shows the "long history was cut" notice: only when its history is too long for the rebuilt text
// and the rebuilt text is what the model gets. A branch offered the real session waits for the gateway's answer
// (mode null) and shows nothing once the branch was opened.
export function forkTruncationNoticeVisible(truncated: boolean, offersSession: boolean,
  mode: "session" | "rebuilt" | null): boolean {
  if (!truncated || mode === "session") return false;
  return !(offersSession && mode === null);
}
