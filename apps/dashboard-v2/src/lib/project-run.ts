export type ProjectRunRequest = {
  id: number; projectKey: string; cwd: string; command: string; title: string;
};
export type ProjectRunState = {
  projectKey: string; status: "starting" | "running" | "exited" | "error" | "closed"; error?: string;
};
export type RunnableProject = { id: number; name: string; repo?: { id: number; repo_path: string } | null };

export function projectRunKey(repoId: number, target = "local"): string {
  if (target !== "local" || !Number.isSafeInteger(repoId) || repoId <= 0) throw new Error("unsupported_project_run");
  return `amadeus.v2.projectRun:${target}:${repoId}`;
}

export function validRunCommand(command: string): boolean {
  return command.trim().length > 0 && command.length <= 8000 && !/[\x00-\x1f\x7f]/.test(command);
}

// Replace the interactive shell so its existing exit/close lifecycle belongs
// to the requested command. The entire command is one shell argument, never
// interpolated into the outer shell's syntax.
export function projectRunInput(command: string): string {
  if (!validRunCommand(command)) throw new Error("invalid_project_run_command");
  return `exec /bin/zsh -lc '${command.replaceAll("'", "'\\''")}'\r`;
}
