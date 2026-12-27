import type { GroupRoom } from "@/lib/api";
import { activityAt, newestActivityFirst } from "../../lib/chat-activity.ts";
import { normalizeProjectPath } from "../../lib/project-path.ts";
import { t } from "@amadeus/chat-core/i18n";

export interface SidebarProject {
  id: number;
  name: string;
  repo_path?: string;
}

export interface SidebarSession {
  brand?: string | null;
  id: number;
  title: string;
  created_at: string;
  last_activity_at?: string | null;
  project_id: number | null;
  parent_session_id: number | null;
}

export interface SidebarThread {
  brand?: string | null;
  id: number;
  title: string;
  updatedAt: Date | string;
  hasBranches: boolean;
}

export interface SidebarSessionGroup {
  key: string;
  name: string;
  threads: SidebarThread[];
}

export function groupSessionsByProject(
  projects: SidebarProject[],
  sessions: SidebarSession[],
  rooms: GroupRoom[] = [],
  homeDir = "",
): SidebarSessionGroup[] {
  const sortedSessions = [...sessions].sort(newestActivityFirst);
  const sessionIds = new Set(sessions.map((session) => session.id));
  const hasBranches = new Set(sessions
    .filter((session) => session.parent_session_id !== null && sessionIds.has(session.parent_session_id))
    .map((session) => session.parent_session_id));
  const toThread = (session: SidebarSession): SidebarThread => ({
    id: session.id,
    ...(session.brand !== undefined ? { brand: session.brand } : {}),
    title: session.title,
    updatedAt: activityAt(session),
    hasBranches: hasBranches.has(session.id),
  });
  const assignedRooms = new Map<number, GroupRoom[]>();
  const unassignedRooms: GroupRoom[] = [];
  for (const room of rooms.filter((candidate) => candidate.kind === "group")) {
    const workDir = normalizeProjectPath(room.work_dir, homeDir);
    const project = [...projects]
      .filter((candidate) => candidate.repo_path)
      .sort((left, right) => normalizeProjectPath(right.repo_path ?? "", homeDir).length - normalizeProjectPath(left.repo_path ?? "", homeDir).length)
      .find((candidate) => {
        const repoPath = normalizeProjectPath(candidate.repo_path ?? "", homeDir);
        return workDir === repoPath || (repoPath === "/" ? workDir.startsWith("/") : workDir.startsWith(`${repoPath}/`));
      });
    if (!project) {
      unassignedRooms.push(room);
      continue;
    }
    const current = assignedRooms.get(project.id) ?? [];
    current.push(room);
    assignedRooms.set(project.id, current);
  }
  const groups = projects.map((project) => {
    const groupChats = assignedRooms.get(project.id) ?? [];
    return {
      key: `project:${project.id}`,
      name: project.name,
      threads: sortedSessions.filter((session) => session.project_id === project.id).map(toThread),
      ...(groupChats.length > 0 ? { groupChats } : {}),
    };
  });
  groups.sort((a, b) => {
    const latestA = latestActivity(a.threads, a.groupChats ?? []);
    const latestB = latestActivity(b.threads, b.groupChats ?? []);
    if (latestA && latestB) return String(latestB).localeCompare(String(latestA));
    if (latestA) return -1;
    if (latestB) return 1;
    return a.name.localeCompare(b.name, "tr");
  });
  const unassigned = sortedSessions
    .filter((session) => session.project_id === null || !projects.some((project) => project.id === session.project_id))
    .map(toThread);
  if (unassigned.length > 0 || unassignedRooms.length > 0) groups.push({
    key: "no-project", name: t("Proje dışı"), threads: unassigned,
    ...(unassignedRooms.length > 0 ? { groupChats: unassignedRooms } : {}),
  });
  return groups;
}

function latestActivity(threads: SidebarThread[], rooms: GroupRoom[]): string | null {
  const timestamps = [
    ...threads.map((thread) => String(thread.updatedAt)),
    ...rooms.map((room) => room.last_message_at ?? room.created_at),
  ].sort((left, right) => right.localeCompare(left));
  return timestamps[0] ?? null;
}
