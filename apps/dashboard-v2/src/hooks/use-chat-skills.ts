import { useCallback, useEffect, useRef, useState } from "react";
import { apiJson, type DashboardSkill } from "@/lib/api";

type ChatSkillsStatus = "loading" | "ready" | "error";
const CHAT_SKILLS_REFRESH_INTERVAL_MS = 30_000;

let cachedSkills: DashboardSkill[] | null = null;
let lastChatSkillsReadAt = 0;
let pendingSkills: Promise<DashboardSkill[]> | null = null;

function loadChatSkills(): Promise<DashboardSkill[]> {
  if (!pendingSkills) {
    lastChatSkillsReadAt = Date.now();
    pendingSkills = apiJson<DashboardSkill[]>("backend", "GET", "/skills")
      .then((skills) => {
        cachedSkills = skills;
        lastChatSkillsReadAt = Date.now();
        return skills;
      })
      .finally(() => { pendingSkills = null; });
  }
  return pendingSkills;
}

export function useChatSkills(): {
  skills: DashboardSkill[];
  status: ChatSkillsStatus;
  refreshIfStale: () => void;
} {
  const [skills, setSkills] = useState<DashboardSkill[]>(() => cachedSkills ?? []);
  const [status, setStatus] = useState<ChatSkillsStatus>(() => cachedSkills !== null ? "ready" : "loading");
  const mountedRef = useRef(false);

  const refresh = useCallback(async (force: boolean) => {
    if (!force && cachedSkills !== null
      && Date.now() - lastChatSkillsReadAt < CHAT_SKILLS_REFRESH_INTERVAL_MS) return;
    try {
      const rows = await loadChatSkills();
      if (!mountedRef.current) return;
      setSkills(rows);
      setStatus("ready");
    } catch {
      if (mountedRef.current && cachedSkills === null) setStatus("error");
    }
  }, []);

  useEffect(() => {
    mountedRef.current = true;
    void refresh(true);
    return () => { mountedRef.current = false; };
  }, [refresh]);

  const refreshIfStale = useCallback(() => refresh(false), [refresh]);

  return { skills: skills.filter((skill) => skill.type === "prompt"), status, refreshIfStale };
}

export function resetChatSkillsCacheForTests(): void {
  cachedSkills = null;
  lastChatSkillsReadAt = 0;
  pendingSkills = null;
}
