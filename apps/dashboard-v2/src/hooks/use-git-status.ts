import { useCallback, useEffect, useRef, useState } from "react";
import { ApiError, apiJsonWithTimeout, type ProjectGitStatus } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

const GIT_STATUS_TIMEOUT_MS = 7_000;
const GIT_STATUS_REMOTE_REFRESH_TIMEOUT_MS = 20_000;

interface GitStatusState {
  status: ProjectGitStatus | null;
  error: string | null;
  // Why there is nothing to show, when that is no failure: a folder outside git, or no git on the computer.
  unavailable?: string | null;
  loading: boolean;
}

function unavailableText(error: unknown): string | null {
  if (!(error instanceof ApiError) || error.status !== 422) return null;
  try {
    const { code } = JSON.parse(error.body) as { code?: string };
    if (code === "not_a_repository") return t("Bu klasör git ile izlenmiyor.");
    if (code === "git_missing") return t("Git kurulu değil. Değişiklikleri burada görmek için git-scm.com adresinden kur.");
  } catch { /* Not the gateway's answer. */ }
  return null;
}

function errorMessage(error: unknown): string {
  if (!(error instanceof ApiError)) return error instanceof Error ? error.message : t("Git durumu alınamadı");
  try {
    const parsed = JSON.parse(error.body) as { error?: string };
    return parsed.error ?? error.body;
  } catch {
    return error.body;
  }
}

export function useGitStatus(workdir: string | null, sending: boolean) {
  const [state, setState] = useState<GitStatusState>({ status: null, error: null, loading: false });
  const requestSequence = useRef(0);
  const wasSending = useRef(sending);
  const previousWorkdir = useRef(workdir);
  const activeRequest = useRef<AbortController | null>(null);

  const refresh = useCallback(async (options?: { refreshRemote?: boolean }) => {
    const sequence = ++requestSequence.current;
    activeRequest.current?.abort();
    activeRequest.current = null;
    if (previousWorkdir.current !== workdir) {
      previousWorkdir.current = workdir;
      setState({ status: null, error: null, loading: Boolean(workdir) });
    }
    if (!workdir) {
      setState({ status: null, error: null, loading: false });
      return;
    }
    const controller = new AbortController();
    activeRequest.current = controller;
    setState((previous) => ({
      status: options?.refreshRemote && previous.status
        ? { ...previous.status, remote_refresh_error: undefined }
        : previous.status,
      error: null,
      loading: true,
    }));
    try {
      const refreshQuery = options?.refreshRemote ? "&refresh_remote=1" : "";
      const response = await apiJsonWithTimeout<ProjectGitStatus>(
        "gateway",
        "GET",
        `/v1/project-git-status?repo_path=${encodeURIComponent(workdir)}${refreshQuery}`,
        undefined,
        options?.refreshRemote ? GIT_STATUS_REMOTE_REFRESH_TIMEOUT_MS : GIT_STATUS_TIMEOUT_MS,
        controller.signal,
      );
      const status: ProjectGitStatus = {
        ...response,
        branches: response.branches ?? [],
        file_stats: response.file_stats ?? [],
      };
      if (sequence === requestSequence.current) setState({ status, error: null, loading: false });
    } catch (error) {
      if (sequence !== requestSequence.current) return;
      const unavailable = unavailableText(error);
      setState({ status: null, error: unavailable ? null : errorMessage(error), unavailable, loading: false });
    }
  }, [workdir]);

  useEffect(() => {
    void refresh();
    return () => activeRequest.current?.abort();
  }, [refresh]);

  useEffect(() => {
    const handleFocus = () => void refresh();
    window.addEventListener("focus", handleFocus);
    return () => window.removeEventListener("focus", handleFocus);
  }, [refresh]);

  useEffect(() => {
    if (wasSending.current && !sending) void refresh();
    wasSending.current = sending;
  }, [sending, refresh]);

  return { ...state, refresh };
}
