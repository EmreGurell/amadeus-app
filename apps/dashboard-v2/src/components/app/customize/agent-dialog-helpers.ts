import { ApiError, apiJson, type AccountStatus, type Provider } from "@/lib/api";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import { LOCAL_ENV } from "@/lib/connection-client";
import { bodylessTargetTail, targetTail } from "@/lib/session-ref";
import { isNativeOnlyBrand } from "@/lib/provider-brands";
import { extraArgsForAgent, hasWritePermissionArgs, initialFilesystemAccess, type AgentForm, type AgentStepId } from "@/components/app/customize/agent-dialog-types";
import { t } from "@amadeus/chat-core/i18n";

export function apiErrorText(error: unknown): string {
  if (error instanceof ApiError) {
    try {
      const body = JSON.parse(error.body) as { message?: unknown; error?: unknown };
      if (typeof body.message === "string") return body.message;
      if (Array.isArray(body.message)) return body.message.join(" · ");
      // The gateway's own answers.
      if (typeof body.error === "string") return body.error;
    } catch {
      if (error.body.trim()) return error.body;
    }
  }
  return error instanceof Error ? error.message : t("Bilinmeyen hata");
}

// The account a turn of this agent would use.
export function agentAccount(form: Pick<AgentForm, "brand" | "accountId">, accounts: AccountStatus[]): AccountStatus | undefined {
  return form.accountId
    ? accounts.find((account) => account.id === form.accountId && account.brand === form.brand)
    : accounts.find((account) => account.brand === form.brand && account.active);
}

// Engine and model of an agent on a provider without a CLI; the gateway refuses the same, but only when a turn runs.
function nativeOnlyIssue(form: AgentForm, accounts: AccountStatus[]): string | null {
  if (form.engine === "cli" || form.engine === "bridge") return t("Bu sağlayıcının kendi programı yok; motor olarak Amadeus'u seç");
  const account = agentAccount(form, accounts);
  if (account && !form.model.trim() && !account.model) return t("Model seçin: hesabın varsayılan modeli yok");
  return null;
}

export function validationIssue(form: AgentForm, create: boolean, providerReady: boolean, providers: Provider[], accounts: AccountStatus[] = []): { message: string; step: AgentStepId } | null {
  // The name comes first: an empty id is most often a name that is not written yet.
  if (!form.name.trim()) return { message: t("Bir ad yaz."), step: "identity" };
  if (create && !form.id.trim()) return { message: t("Bir ID yaz."), step: "identity" };
  if (!form.task.trim()) return { message: t("Botun ne yapacağını yaz."), step: "instructions" };
  if (!form.persona.trim()) return { message: t("Botun kişiliğini yaz."), step: "instructions" };
  if (!form.brand.trim()) return { message: t("Bir sağlayıcı seç."), step: "runtime" };
  if (create && !providerReady) return { message: t("Sağlayıcılar yükleniyor, birazdan yeniden dene."), step: "runtime" };
  if (create && !providers.some((provider) => provider.id === form.brand && ["cloud_cli", "local", "api"].includes(provider.kind))) {
    return { message: t("Seçilen sağlayıcı artık listede yok; başkasını seç."), step: "runtime" };
  }
  const nativeIssue = isNativeOnlyBrand(form.brand, providers) ? nativeOnlyIssue(form, accounts) : null;
  if (nativeIssue) return { message: nativeIssue, step: "runtime" };
  for (const [label, value] of [[t("Zaman aşımı"), form.timeoutSeconds], [t("Azami tur"), form.maxTurns]] as const) {
    if (value.trim() && (!Number.isSafeInteger(Number(value)) || Number(value) <= 0)) {
      return { message: t("{label} pozitif tam sayı olmalı", { label }), step: "advanced" };
    }
  }
  return null;
}

// `env`: where the bot lives (this computer, or a server id).
export async function saveAgent(agent: AdminAgent | undefined, form: AgentForm, env: string = LOCAL_ENV): Promise<AdminAgent> {
  const ownAgentId = agent?.id ?? form.id.trim();
  const originalExtraArgs = agent?.extra_args ?? [];
  const extraArgs = extraArgsForAgent(originalExtraArgs, form.brand, form.filesystemAccess);
  const filesystemAccessChanged = agent !== undefined
    && form.filesystemAccess !== initialFilesystemAccess(agent);
  const derivedAccessFlagRemoved = agent !== undefined
    && (typeof agent.filesystem_access !== "string" || agent.filesystem_access.trim() === "")
    && agent.brand === "claude"
    && hasWritePermissionArgs(originalExtraArgs)
    && !hasWritePermissionArgs(extraArgs);
  const brandChanged = agent !== undefined && form.brand !== agent.brand;
  const extraArgsChanged = originalExtraArgs.length !== extraArgs.length
    || originalExtraArgs.some((arg, index) => arg !== extraArgs[index]);
  const common = {
    name: form.name.trim(), persona: form.persona.trim(), task: form.task.trim(), brand: form.brand,
    account_id: form.accountId || null, model: form.brand === "ollama" ? "" : form.model.trim(),
    engine: form.engine, allow_local_fallback: form.allowLocalFallback, disabled: form.disabled, agent_type: form.agentType,
    approval_mode: form.approvalMode,
    workspace_mode: form.workspaceMode,
    delegation_enabled: form.delegationEnabled, delegation_allowed_agents: form.delegationAllowedAgents.filter((id) => id !== ownAgentId),
    memory_read_scopes: form.memoryReadScopes, memory_write_policy: form.memoryWritePolicy,
    memory_isolated: form.memoryIsolated,
    timeout_seconds: form.timeoutSeconds ? Number(form.timeoutSeconds) : null,
    max_turns: form.maxTurns ? Number(form.maxTurns) : null,
  };
  if (!agent) {
    return apiJson<AdminAgent>("backend", "POST", "/agents", {
      id: form.id.trim(), ...common, filesystem_access: form.filesystemAccess, extra_args: extraArgs,
    }, ...targetTail(env));
  }
  // Partial PUT preserves legacy extra_args, secrets and max-depth fields.
  return apiJson<AdminAgent>("backend", "PUT", `/agents/${encodeURIComponent(agent.id)}`, {
    ...common,
    ...(filesystemAccessChanged || derivedAccessFlagRemoved ? { filesystem_access: form.filesystemAccess } : {}),
    ...(filesystemAccessChanged || (brandChanged && extraArgsChanged) ? { extra_args: extraArgs } : {}),
  }, ...targetTail(env));
}

interface SkillChange {
  id: string;
  method: "POST" | "DELETE";
}

export async function syncSkillChanges(agentId: string, selected: string[], original: string[], env: string = LOCAL_ENV): Promise<{
  next: string[];
  failures: string[];
}> {
  const changes: SkillChange[] = [
    ...selected.filter((id) => !original.includes(id)).map((id) => ({ id, method: "POST" as const })),
    ...original.filter((id) => !selected.includes(id)).map((id) => ({ id, method: "DELETE" as const })),
  ];
  const next = new Set(original);
  const failures: string[] = [];
  for (const change of changes) {
    const path = `/agents/${encodeURIComponent(agentId)}/skills/${encodeURIComponent(change.id)}`;
    try {
      await apiJson<unknown>("backend", change.method, path, ...bodylessTargetTail(env));
      if (change.method === "POST") next.add(change.id);
      else next.delete(change.id);
    } catch (error) {
      const action = change.method === "POST" ? t("atanamadı") : t("kaldırılamadı");
      failures.push(`${change.id} ${action}: ${apiErrorText(error)}`);
    }
  }
  return { next: [...next], failures };
}
