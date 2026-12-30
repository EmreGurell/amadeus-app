import { createContext } from "react";
import { ApiError, apiJson } from "@/lib/api";
import { targetTail } from "@/lib/session-ref";
import { t } from "@amadeus/chat-core/i18n";

// The model's plugin install request (RequestPluginInstall, H8.2-4) is answered at the question's endpoint with
// exactly {"installed": {"plugin_id"}} or {"dismissed": true}.

export type PluginRequestReply = { installed: { plugin_id: string } } | { dismissed: true };
export type PluginRequestResult = "sent" | "gone";

// 404: answered elsewhere, withdrawn, or its turn ended; the card stops asking.
// `env` is where the chat runs ("local", or a server id): the answer goes to the gateway that asked.
export async function answerPluginRequest(approvalId: string, body: PluginRequestReply, env?: string): Promise<PluginRequestResult> {
  try {
    await apiJson<void>("gateway", "POST", `/v1/harness/approvals/${encodeURIComponent(approvalId)}/answer`, body, ...targetTail(env));
    return "sent";
  } catch (error) {
    if (error instanceof ApiError && error.status === 404) return "gone";
    throw error;
  }
}

export type PluginRequestSent = { installed: string } | { dismissed: true } | { gone: true };

// What this window already did for a card, so one that remounts before approval.decided arrives neither asks nor
// installs again. `installedNotTold` is a plugin that is installed but whose answer did not get through.
const settled = new Map<string, PluginRequestSent>();
const installedNotTold = new Map<string, string>();
export const settledPluginRequest = (approvalId: string): PluginRequestSent | null => settled.get(approvalId) ?? null;
export const rememberPluginRequest = (approvalId: string, sent: PluginRequestSent) => { settled.set(approvalId, sent); installedNotTold.delete(approvalId); };
export const installedNotToldOf = (approvalId: string): string | null => installedNotTold.get(approvalId) ?? null;
export const rememberInstalledNotTold = (approvalId: string, pluginId: string) => { installedNotTold.set(approvalId, pluginId); };
/** For tests. */
export const forgetPluginRequests = () => { settled.clear(); installedNotTold.clear(); };

// The agent the chat talks to, when it is a registered bot: the install window offers to add the plugin to it.
export interface PluginRequestAgent { id: string; name: string }
export const PluginRequestAgentContext = createContext<PluginRequestAgent | null>(null);

// The backend the chat's gateway reads its installed plugins from is the chat's own: a server chat's calls go to
// that server's backend through the same target as its answer.
export const pluginTarget = (env: string | undefined): string | undefined => targetTail(env)[2];

/** One plugin skill the install window may add to the bot. */
export interface PluginSummarySkill { id: string; name: string; kind: "skill" | "command"; assigned_to: string[] }
export interface PluginSummary { id: string; name: string; source: string; active: boolean; skills: PluginSummarySkill[] }

/**
 * Adds the plugin's skills (not its commands) to one agent, one by one through the single-assignment endpoint, and
 * returns the names that could not be added. Never throws: the install stands either way.
 */
export async function assignPluginSkills(pluginId: string, agentId: string, target: string | undefined): Promise<string[]> {
  let summary: PluginSummary;
  try {
    summary = await apiJson<PluginSummary>("backend", "GET", `/plugins/${encodeURIComponent(pluginId)}/summary`, undefined, undefined, undefined, target);
  } catch {
    return [t("(beceri listesi okunamadı)")];
  }
  return assignSkillsToAgent(agentId, summary.skills.filter((entry) => entry.kind === "skill"), target);
}

/** Gives a connection to the chats with no bot chosen; returns its name when that did not take (an older backend). */
export async function giveToBotlessChats(skill: { id: string; name: string }): Promise<string[]> {
  try {
    const saved = await apiJson<{ botless?: boolean }>("backend", "PUT", `/skills/${encodeURIComponent(skill.id)}`, { botless: true });
    return saved.botless ? [] : [skill.name];
  } catch {
    return [skill.name];
  }
}

/**
 * The single-assignment endpoint, one skill at a time; returns the names that could not be added. Shared by the
 * plugin install window and the Claude Code import window.
 */
export async function assignSkillsToAgent(agentId: string, skills: { id: string; name: string }[], target?: string): Promise<string[]> {
  const failed: string[] = [];
  for (const skill of skills) {
    try {
      await apiJson("backend", "POST", `/agents/${encodeURIComponent(agentId)}/skills/${encodeURIComponent(skill.id)}`, undefined, undefined, undefined, target);
    } catch {
      failed.push(skill.name);
    }
  }
  return failed;
}
