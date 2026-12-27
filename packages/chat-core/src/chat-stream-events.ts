const streamEventTypes = new Set([
  "text", "thinking", "tool_use", "tool_result", "error", "done", "approval_request", "waiting_account",
  "session", "image_generation", "approval.decided", "compact", "compacting",
  // A message given to the running turn that the model started on (N41): a mid-turn user item.
  "user_message",
  // The native loop sends a failed request again (H3.1f-2): what that request streamed is taken back
  // (transcript.ts). Only native turns send it; a CLI turn never does.
  "provider_retry",
  // A native main chat's request moved to another account (H3.2c): a one-line notice (transcript.ts).
  "account_switch",
  // A one-line notice of the turn (H3.6h: the external connectors a native turn goes on without).
  "notice",
  // The model put the chat in plan mode (H5.1f, native EnterPlanMode): a one-line notice (transcript.ts); the client
  // reads the chat's plan state from it (planModeOfEvent).
  "plan_mode",
  // The chat's goal changed (H7.1a/b): a one-line notice (transcript.ts); the goal card reads the goal from it. It can
  // come after the turn's done (the goal loop's accounting), so a stream is read until the gateway closes it.
  "goal",
  // The model's short notice to the person (H7.3a, NotifyUser): a user_notice item of its own (transcript.ts). The turn
  // goes on after it; how a client shows it (and whether it raises a system notification) is the client's.
  "user_notice",
  // Files the model handed to the person (H7.3c-1, SendFileToUser): a user_file item of its own (transcript.ts), each
  // file an attachment the client reads from GET /v1/attachments/{id}.
  "user_file",
  // A page the model shows the person (H7.3d-1, Artifact): a user_artifact item of its own (transcript.ts), the page an
  // attachment the client reads the same way and draws in a guarded frame of its own.
  "user_artifact",
]);

export function isStreamEventAllowed(type: string): boolean {
  return streamEventTypes.has(type);
}
