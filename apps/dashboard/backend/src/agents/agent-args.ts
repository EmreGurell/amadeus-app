const CLAUDE_PERMISSION_MODE_FLAG = '--permission-mode';
const LEGACY_CLAUDE_PERMISSION_MODES = new Set(['acceptEdits', 'default']);

export interface NormalizedAgentArgs {
  extraArgs: string[];
  filesystemAccess: string | null | undefined;
  removedPermissionMode: boolean;
}

export function normalizeLegacyClaudePermissionArgs(
  brand: string,
  extraArgs: string[],
  filesystemAccess: string | null | undefined,
): NormalizedAgentArgs {
  if (brand === 'claude') {
    return { extraArgs, filesystemAccess, removedPermissionMode: false };
  }

  const normalized: string[] = [];
  let removedPermissionMode = false;
  for (let index = 0; index < extraArgs.length; index += 1) {
    if (
      extraArgs[index] === CLAUDE_PERMISSION_MODE_FLAG &&
      LEGACY_CLAUDE_PERMISSION_MODES.has(extraArgs[index + 1])
    ) {
      removedPermissionMode = true;
      index += 1;
      continue;
    }
    normalized.push(extraArgs[index]);
  }

  return {
    extraArgs: removedPermissionMode ? normalized : extraArgs,
    filesystemAccess:
      removedPermissionMode && (filesystemAccess == null || filesystemAccess.trim() === '')
        ? 'workspace_rw'
        : filesystemAccess,
    removedPermissionMode,
  };
}
