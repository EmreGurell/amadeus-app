import type { AgentForm } from "@/components/app/customize/agent-dialog-types";
import { saveAgent, syncSkillChanges } from "@/components/app/customize/agent-dialog-helpers";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import { LOCAL_ENV } from "@/lib/connection-client";

export type SavedAgent =
  | { stopped: true; agent: AdminAgent }
  | { stopped: false; agent: AdminAgent; skillIds: string[]; failures: string[] };

// The one save path of a bot, for the detailed editor and the short form alike: the bot itself (created when there is
// no target yet, updated otherwise), then its skill assignments. Pass the bot that was created by an earlier try as
// `target` and the assignments already made as `originalSkillIds`, and a retry creates nothing twice.
// `beforeSkills` runs between the two; returning false stops before the assignments.
export async function saveAgentWithSkills({ target, form, originalSkillIds, beforeSkills, env = LOCAL_ENV }: {
  target: AdminAgent | undefined;
  form: AgentForm;
  originalSkillIds: string[];
  beforeSkills?: (agent: AdminAgent) => Promise<boolean>;
  // Where the bot is saved: this computer or a server id. Its skills go to the same place.
  env?: string;
}): Promise<SavedAgent> {
  const agent = await saveAgent(target, form, env);
  if (beforeSkills && !await beforeSkills(agent)) return { stopped: true, agent };
  const assignments = await syncSkillChanges(agent.id, form.skillIds, originalSkillIds, env);
  return { stopped: false, agent, skillIds: assignments.next, failures: assignments.failures };
}
