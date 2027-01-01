import { useCallback, useRef, useState } from "react";
import { apiJson, type DashboardSkill } from "@/lib/api";
import { LOCAL_ENV } from "@/lib/connection-client";
import { bodylessTargetTail, targetTail } from "@/lib/session-ref";
import { useCustomizeRefresh } from "@/hooks/use-customize-refresh";
import { tServer } from "@amadeus/chat-core/i18n";

type SkillsStatus = "loading" | "ready" | "error";

function errorText(error: unknown): string {
  return tServer(error instanceof Error ? error.message : String(error));
}

// `env`: this computer ("local") or a server id; the skills are that environment's.
export function useSkills(env: string = LOCAL_ENV) {
  const [skills, setSkills] = useState<DashboardSkill[]>([]);
  const [status, setStatus] = useState<SkillsStatus>("loading");
  const requestId = useRef(0);
  const mutationVersion = useRef(0);
  const currentEnv = useRef(env);
  currentEnv.current = env;

  const refresh = useCallback(async (): Promise<boolean> => {
    const current = ++requestId.current;
    const currentMutationVersion = mutationVersion.current;
    try {
      const rows = await apiJson<DashboardSkill[]>("backend", "GET", "/skills", ...bodylessTargetTail(env));
      if (currentEnv.current !== env || current !== requestId.current || currentMutationVersion !== mutationVersion.current) return false;
      setSkills(rows);
      setStatus("ready");
      return true;
    } catch {
      if (currentEnv.current === env && current === requestId.current && currentMutationVersion === mutationVersion.current) setStatus("error");
      return false;
    }
  }, [env]);

  useCustomizeRefresh(refresh);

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
    } catch (error) {
      throw new Error(errorText(error));
    } finally {
      mutationVersion.current += 1;
    }
    await refresh();
  }, [env, refresh]);

  return { skills, status, toggleActive, remove, refresh };
}
