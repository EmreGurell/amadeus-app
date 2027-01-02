import type { ApprovalMode, MobileConnectionConfig } from './entities.ts';

export type ChatStreamEvent = { type: string; seq?: number } & Record<string, unknown>;
export type ChatTurnRequest = {
  prompt: string;
  // What the person typed, when `prompt` carries more (an automation's result ahead of it, H7.2e): the journal and the
  // chat list show this, the model gets `prompt`.
  display_prompt?: string;
  agent_id?: string;
  session_id?: string;
  cli_session_id?: string;
  model?: string;
  brand?: string;
  // Always sent: it is what the screen shows, and overrides the agent's own.
  approval_mode?: ApprovalMode;
  account_id?: string;
  effort?: string;
  fast?: boolean;
  workdir?: string;
  chat_project_id?: number;
  skill_ids?: string[];
  // Ids of files already uploaded to the gateway (at most 10).
  attachments?: string[];
  wait_for_account?: boolean;
  // Claude plan mode for this turn (read-only tools, ends with a plan). Only ever sent as true; off means the field is absent.
  plan_mode?: true;
  // The chat on this server's backend (chat-<its number>, the desktop's journalConversationId) and this message's own id
  // (the id of its user item, unique in the chat): the gateway journals the turn under them and keeps the conversation
  // id in an automatic-resume intent. Sent together, only once the chat has a stored row (a new chat's first turn has
  // none). The backend proxy checks both shapes (gateway-proxy.ts deviceStreamBody).
  conversation_id?: string;
  client_message_id?: string;
  // Only to a gateway that announces chat.resume (VPS-3): whether a usage limit ending this turn may be resumed by the
  // server when it resets. Absent anywhere else.
  auto_resume?: boolean;
};
export type ChatTurnStream = { turnId?: string; events: AsyncIterable<ChatStreamEvent> };
// Continue mode of an approved plan (desktop lib/plan-approval.ts) and the note of a rejected one. Both are optional:
// an absent field is never sent as an empty one. The backend proxy (not the gateway) answers 403 to any device body
// outside its allowlist (apps/dashboard/backend/src/gateway-proxy.ts deviceDecisionBody): only `decision`, `mode` and
// `message` keys; `mode` in {default, acceptEdits} only with "once"; `message` a non-empty string of at most 2000 code
// points only with "deny".
export type PlanContinueMode = 'default' | 'acceptEdits';
export interface ApprovalAnswerOptions { mode?: PlanContinueMode; message?: string }
// "always" also lets the bot do the same thing later without asking.
export type ApprovalDecisionChoice = 'once' | 'always' | 'deny';
export type DecideApproval = (approvalId: string, decision: ApprovalDecisionChoice, answer?: ApprovalAnswerOptions) => void | Promise<void>;
// The answer to the model's question (AskUserQuestion, H2.9b): answers keyed by question text (a label or free text; a
// list of them for a multi-select question), or a dismissal. Sent to POST /v1/harness/approvals/{id}/answer.
export type QuestionReplyBody = { answers: Record<string, string | string[]> } | { dismissed: true };
export type AnswerQuestion = (approvalId: string, body: QuestionReplyBody) => void | Promise<void>;
export interface ChatTransport {
  start(config: MobileConnectionConfig, request: ChatTurnRequest, signal?: AbortSignal): Promise<ChatTurnStream>;
  // Stops the turn on the gateway; closing the stream alone only unsubscribes. An already finished turn is not an error.
  cancel(config: MobileConnectionConfig, turnId: string): Promise<void>;
  // Answers a pending approval.
  // `options.mode` rides only with "once", `options.message` (trimmed, 1..2000 characters) only with "deny".
  decideApproval(config: MobileConnectionConfig, approvalId: string, decision: ApprovalDecisionChoice, options?: ApprovalAnswerOptions): Promise<void>;
  // Changes the mode of the chat that runs as this CLI session, for a turn already going; absent on the replay fixture.
  setApprovalMode?(config: MobileConnectionConfig, cliSessionId: string, mode: ApprovalMode): Promise<void>;
  resume(config: MobileConnectionConfig, turnId: string, afterSeq: number, signal?: AbortSignal): Promise<ChatTurnStream>;
  // Answers a pending question. Absent on a transport that cannot (the replay fixture): the card then reports it.
  answerQuestion?(config: MobileConnectionConfig, approvalId: string, body: QuestionReplyBody): Promise<void>;
  // Tells the gateway a finished turn is stored, so it is released (and no other client recovers it again). Only used
  // for a server's resume turn the phone wrote itself; absent on a transport that cannot (the replay fixture).
  ack?(config: MobileConnectionConfig, turnId: string): Promise<void>;
}
