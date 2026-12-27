import type { AdminAgent } from "@/hooks/use-agents-admin";

export type AgentStepId = "identity" | "instructions" | "runtime" | "workspace" | "policy" | "skills" | "advanced";

const WRITE_PERMISSION_ARGS = ["--permission-mode", "acceptEdits"] as const;
const WORKSPACE_RW_ACCESS = "workspace_rw";
const FILESYSTEM_ACCESS_WITH_WRITE_FLAG = new Set([WORKSPACE_RW_ACCESS, "full"]);

export interface AgentForm {
  id: string;
  name: string;
  persona: string;
  task: string;
  brand: string;
  accountId: string;
  model: string;
  engine: string;
  approvalMode: "ask" | "auto_risky" | "full_auto";
  allowLocalFallback: boolean;
  disabled: boolean;
  agentType: string;
  filesystemAccess: string;
  workspaceMode: string;
  delegationEnabled: boolean;
  delegationAllowedAgents: string[];
  memoryReadScopes: string[];
  memoryWritePolicy: string;
  memoryIsolated: boolean;
  skillIds: string[];
  timeoutSeconds: string;
  maxTurns: string;
}

export function hasWritePermissionArgs(extraArgs: string[]): boolean {
  return extraArgs.some((arg, index) => (
    arg === WRITE_PERMISSION_ARGS[0] && extraArgs[index + 1] === WRITE_PERMISSION_ARGS[1]
  ));
}

export function initialFilesystemAccess(agent?: AdminAgent): string {
  const filesystemAccess = agent?.filesystem_access;
  if (typeof filesystemAccess === "string" && filesystemAccess.trim() !== "") return filesystemAccess;

  const hasClaudeWritePermission = agent?.brand === "claude"
    && hasWritePermissionArgs(agent.extra_args ?? []);
  return hasClaudeWritePermission ? WORKSPACE_RW_ACCESS : "";
}

export function extraArgsForAgent(extraArgs: string[], brand: string, filesystemAccess: string): string[] {
  const preservedArgs: string[] = [];
  for (let index = 0; index < extraArgs.length; index++) {
    if (extraArgs[index] === WRITE_PERMISSION_ARGS[0] && extraArgs[index + 1] === WRITE_PERMISSION_ARGS[1]) {
      index++;
      continue;
    }
    preservedArgs.push(extraArgs[index]);
  }
  return brand === "claude" && FILESYSTEM_ACCESS_WITH_WRITE_FLAG.has(filesystemAccess)
    ? [...preservedArgs, ...WRITE_PERMISSION_ARGS]
    : preservedArgs;
}

export function agentFormFrom(agent?: AdminAgent): AgentForm {
  return {
    id: agent?.id ?? "",
    name: agent?.name ?? "",
    persona: agent?.persona ?? "",
    task: agent?.task ?? "",
    brand: agent?.brand ?? "claude",
    accountId: agent?.account_id ?? "",
    model: agent?.model ?? "",
    engine: agent?.engine ?? "",
    approvalMode: agent?.approval_mode || "ask",
    allowLocalFallback: agent?.allow_local_fallback ?? false,
    disabled: agent?.disabled ?? false,
    agentType: agent?.agent_type ?? "",
    filesystemAccess: initialFilesystemAccess(agent),
    workspaceMode: agent?.workspace_mode ?? "",
    delegationEnabled: agent?.delegation_enabled ?? false,
    delegationAllowedAgents: [...(agent?.delegation_allowed_agents ?? [])],
    memoryReadScopes: [...(agent?.memory_read_scopes ?? [])],
    memoryWritePolicy: agent?.memory_write_policy ?? "",
    memoryIsolated: agent?.memory_isolated === true,
    skillIds: [...(agent?.skill_ids ?? [])],
    timeoutSeconds: agent?.timeout_seconds ? String(agent.timeout_seconds) : "",
    maxTurns: agent?.max_turns ? String(agent.max_turns) : "",
  };
}
