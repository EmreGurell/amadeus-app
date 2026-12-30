import { useCallback, useEffect, useRef, useState } from "react";
import { bodylessTargetTail, targetTail } from "@/lib/session-ref";
import { openUrl } from "@tauri-apps/plugin-opener";
import { apiJson, type DashboardSkill, type SkillConnection } from "@/lib/api";
import { useCustomizeRefresh, type CustomizeRefreshResult } from "@/hooks/use-customize-refresh";
import { t, tServer } from "@amadeus/chat-core/i18n";

const GMAIL_POLL_INTERVAL_MS = 2_000;
const GMAIL_POLL_TIMEOUT_MS = 2 * 60 * 1_000;

export type ConnectionCheck = "checking" | "connected" | "denied" | "error";

export interface GmailStatus {
  client_ready: boolean;
  connected: boolean;
}

interface DiscordStatus {
  connected: boolean;
}

type ConnectorStatus = "loading" | "ready" | "error";
type RequestState<T> = { kind: "ready"; value: T } | { kind: "error" };
export type ConnectorConnectionStatus = "loading" | "connected" | "disconnected" | "error";

function connectionStatus<T extends { connected: boolean }>(state: RequestState<T> | null): ConnectorConnectionStatus {
  if (state === null) return "loading";
  if (state.kind === "error") return "error";
  return state.value.connected ? "connected" : "disconnected";
}

function settledValue<T>(result: PromiseSettledResult<T>): RequestState<T> {
  return result.status === "fulfilled" ? { kind: "ready", value: result.value } : { kind: "error" };
}

function errorText(error: unknown): string {
  return tServer(error instanceof Error ? error.message : String(error));
}

/** `check: false` reads the list without trying every connection. */
export function useConnectors(env = "local", { check = true }: { check?: boolean } = {}) {
  const [skills, setSkills] = useState<DashboardSkill[]>([]);
  const [status, setStatus] = useState<ConnectorStatus>("loading");
  const [connectionChecks, setConnectionChecks] = useState<Record<string, ConnectionCheck>>({});
  const [gmail, setGmail] = useState<RequestState<GmailStatus> | null>(null);
  const [gmailConnecting, setGmailConnecting] = useState(false);
  const [gmailConnectWarning, setGmailConnectWarning] = useState<string | null>(null);
  const [discord, setDiscord] = useState<RequestState<DiscordStatus> | null>(null);
  const requestId = useRef(0);
  const mutationVersion = useRef(0);
  const gmailAttemptId = useRef(0);
  const gmailConnectingRef = useRef(false);
  const gmailPollTimer = useRef<ReturnType<typeof setInterval> | null>(null);
  const gmailTimeoutTimer = useRef<ReturnType<typeof setTimeout> | null>(null);

  const stopGmailPolling = useCallback(() => {
    if (gmailPollTimer.current !== null) {
      window.clearInterval(gmailPollTimer.current);
      gmailPollTimer.current = null;
    }
    if (gmailTimeoutTimer.current !== null) {
      window.clearTimeout(gmailTimeoutTimer.current);
      gmailTimeoutTimer.current = null;
    }
  }, []);

  useEffect(() => () => {
    gmailAttemptId.current += 1;
    stopGmailPolling();
  }, [stopGmailPolling]);

  const refresh = useCallback(async (): Promise<CustomizeRefreshResult> => {
    const current = ++requestId.current;
    const currentMutationVersion = mutationVersion.current;
    const [allSkills, gmailResult, discordResult] = await Promise.allSettled([
      apiJson<DashboardSkill[]>("backend", "GET", "/skills", ...bodylessTargetTail(env)),
      apiJson<GmailStatus>("backend", "GET", "/gmail/status", ...bodylessTargetTail(env)),
      apiJson<DiscordStatus>("backend", "GET", "/discord/status", ...bodylessTargetTail(env)),
    ]);
    if (current !== requestId.current || currentMutationVersion !== mutationVersion.current) {
      return { backend: false, gateway: false };
    }
    setGmail(settledValue(gmailResult));
    setDiscord(settledValue(discordResult));
    if (allSkills.status === "rejected") {
      setStatus("error");
      return { backend: false, gateway: false };
    }

    const mcpSkills = allSkills.value.filter((skill) => skill.type === "mcp");
    setSkills(mcpSkills);
    setStatus("ready");
    if (!check) return { backend: gmailResult.status === "fulfilled" && discordResult.status === "fulfilled", gateway: true };
    setConnectionChecks(Object.fromEntries(mcpSkills.map((skill) => [skill.id, "checking" as const])));

    const checks = await Promise.all(mcpSkills.map(async (skill) => {
      try {
        const result = await apiJson<{ connected: boolean; reason?: string }>("gateway", "POST", "/v1/skills/test-connection", {
          connection: skill.connection as SkillConnection,
          skill_id: skill.id,
        }, ...targetTail(env));
        return { id: skill.id, state: result.connected ? "connected" as const : result.reason === "denied" ? "denied" as const : "error" as const, succeeded: true };
      } catch {
        return { id: skill.id, state: "error" as const, succeeded: false };
      }
    }));
    if (current !== requestId.current || currentMutationVersion !== mutationVersion.current) {
      return { backend: false, gateway: false };
    }
    setConnectionChecks(Object.fromEntries(checks.map(({ id, state }) => [id, state])));
    return {
      backend: gmailResult.status === "fulfilled" && discordResult.status === "fulfilled",
      gateway: checks.every((one) => one.succeeded),
    };
  }, [check, env]);

  useCustomizeRefresh(refresh, ["backend", "gateway"]);

  const toggleActive = useCallback(async (skill: DashboardSkill, active: boolean) => {
    mutationVersion.current += 1;
    setSkills((current) => current.map((row) => row.id === skill.id ? { ...row, active } : row));
    try {
      await apiJson<DashboardSkill>("backend", "PUT", `/skills/${encodeURIComponent(skill.id)}`, { active }, ...targetTail(env));
    } catch (error) {
      setSkills((current) => current.map((row) => row.id === skill.id ? { ...row, active: skill.active } : row));
      throw new Error(errorText(error));
    } finally {
      mutationVersion.current += 1;
    }
    await refresh();
  }, [env, refresh]);

  const remove = useCallback(async (skill: DashboardSkill) => {
    mutationVersion.current += 1;
    try {
      await apiJson<{ status: string }>("backend", "DELETE", `/skills/${encodeURIComponent(skill.id)}`, ...bodylessTargetTail(env));
      setSkills((current) => current.filter((row) => row.id !== skill.id));
      setConnectionChecks((current) => {
        const next = { ...current };
        delete next[skill.id];
        return next;
      });
    } catch (error) {
      throw new Error(errorText(error));
    } finally {
      mutationVersion.current += 1;
    }
    await refresh();
  }, [env, refresh]);

  const disconnectGmail = useCallback(async () => {
    mutationVersion.current += 1;
    gmailAttemptId.current += 1;
    stopGmailPolling();
    gmailConnectingRef.current = false;
    setGmailConnecting(false);
    setGmailConnectWarning(null);
    try {
      await apiJson<{ ok: true }>("backend", "POST", "/gmail/disconnect", ...bodylessTargetTail(env));
      setGmail((current) => current?.kind === "ready"
        ? { kind: "ready", value: { ...current.value, connected: false } }
        : current);
    } catch (error) {
      throw new Error(errorText(error));
    } finally {
      mutationVersion.current += 1;
    }
    await refresh();
  }, [env, refresh, stopGmailPolling]);

  const finishGmailAttempt = useCallback((attempt: number, timedOut: boolean, lastPollError?: unknown) => {
    if (gmailAttemptId.current !== attempt) return;
    stopGmailPolling();
    if (timedOut) {
      if (lastPollError !== undefined) console.warn("Gmail bağlantı durumu alınamadı:", lastPollError);
      setGmailConnectWarning(t("Gmail bağlanamadı"));
    }
    gmailConnectingRef.current = false;
    setGmailConnecting(false);
    mutationVersion.current += 1;
    gmailAttemptId.current += 1;
  }, [stopGmailPolling]);

  const beginGmailPolling = useCallback((attempt: number) => {
    let requestInFlight = false;
    let lastPollError: unknown;
    gmailPollTimer.current = window.setInterval(async () => {
      if (requestInFlight || gmailAttemptId.current !== attempt) return;
      requestInFlight = true;
      try {
        const next = await apiJson<GmailStatus>("backend", "GET", "/gmail/status", ...bodylessTargetTail(env));
        if (gmailAttemptId.current !== attempt) return;
        setGmail({ kind: "ready", value: next });
        if (next.connected) {
          setGmailConnectWarning(null);
          finishGmailAttempt(attempt, false);
        }
      } catch (error) {
        if (gmailAttemptId.current === attempt) lastPollError = error;
      } finally {
        requestInFlight = false;
      }
    }, GMAIL_POLL_INTERVAL_MS);
    gmailTimeoutTimer.current = window.setTimeout(
      () => finishGmailAttempt(attempt, true, lastPollError),
      GMAIL_POLL_TIMEOUT_MS,
    );
  }, [env, finishGmailAttempt]);

  const connectGmail = useCallback(async () => {
    if (gmailConnectingRef.current) return;
    const attempt = ++gmailAttemptId.current;
    gmailConnectingRef.current = true;
    mutationVersion.current += 1;
    setGmailConnecting(true);
    setGmailConnectWarning(null);
    stopGmailPolling();

    try {
      const response = await apiJson<{ url?: string }>("backend", "POST", "/gmail/connect", ...bodylessTargetTail(env));
      if (gmailAttemptId.current !== attempt) return;
      if (!response.url) throw new Error(t("Yetkilendirme adresi alınamadı"));
      await openUrl(response.url);
      if (gmailAttemptId.current !== attempt) return;
      beginGmailPolling(attempt);
    } catch (error) {
      if (gmailAttemptId.current === attempt) {
        console.warn("Gmail bağlantısı başlatılamadı:", error);
        setGmailConnectWarning(t("Gmail bağlanamadı"));
        gmailConnectingRef.current = false;
        setGmailConnecting(false);
        mutationVersion.current += 1;
        gmailAttemptId.current += 1;
      }
    }
  }, [env, beginGmailPolling, stopGmailPolling]);

  return {
    skills,
    status,
    connectionChecks,
    gmail,
    gmailStatus: connectionStatus(gmail),
    gmailConnecting,
    gmailConnectWarning,
    discord,
    discordStatus: connectionStatus(discord),
    toggleActive,
    remove,
    connectGmail,
    disconnectGmail,
    refresh,
  };
}
