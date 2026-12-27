import { useAutomationEnvironment } from "./automation-environment";
import type { AccountStatus, Agent, Provider } from "@/lib/api";
import {
  brandTarget,
  ModelPicker,
  type ChatTarget,
  type ModelPickerCatalog,
} from "@/components/app/model-picker";
import type { AutomationTarget } from "./automation-types";
import { t } from "@amadeus/chat-core/i18n";

function toChatTarget(target: AutomationTarget | null, agents: Agent[]): ChatTarget | null {
  if (!target) return null;
  if (target.kind === "agent") {
    return {
      kind: "agent",
      agent: agents.find((agent) => agent.id === target.agentId) ?? {
        id: target.agentId, name: target.agentId, brand: "", engine: null, disabled: true,
      },
    };
  }
  return brandTarget(target.brand, {
    accountId: target.accountId,
    model: target.model,
    effort: target.effort,
    fast: target.fast,
  });
}

function fromChatTarget(target: ChatTarget): AutomationTarget {
  if (target.kind === "agent") return { kind: "agent", agentId: target.agent.id };
  return {
    kind: "brand",
    brand: target.brand,
    ...(target.accountId ? { accountId: target.accountId } : {}),
    ...(target.model ? { model: target.model } : {}),
    ...(target.effort ? { effort: target.effort } : {}),
    ...(target.fast !== undefined ? { fast: target.fast } : {}),
  };
}

export function AutomationTargetSelect({
  value,
  id,
  agents,
  providers,
  accounts,
  catalog,
  onChange,
  onOpenSettings,
  disabled = false,
  ariaLabel = t("Çalıştıranı seç"),
  emptyLabel = t("Bot veya model seç"),
  triggerClassName,
}: {
  value: AutomationTarget | null;
  id?: string;
  agents: Agent[];
  providers: Provider[];
  accounts: AccountStatus[];
  catalog?: ModelPickerCatalog;
  onChange: (target: AutomationTarget) => void;
  onOpenSettings: () => void;
  disabled?: boolean;
  ariaLabel?: string;
  emptyLabel?: string;
  triggerClassName?: string;
}) {
  const env = useAutomationEnvironment();
  const modelCatalog = catalog ?? {
    providers,
    accounts,
    loaded: true,
    accountsLoaded: true,
    refresh: async () => {},
  };
  return <ModelPicker
    env={env}
    agents={agents}
    catalog={modelCatalog}
    value={toChatTarget(value, agents)}
    triggerId={id}
    disabled={disabled}
    requireExplicitModel
    ariaLabel={ariaLabel}
    emptyLabel={emptyLabel}
    triggerClassName={triggerClassName}
    onChange={(target) => onChange(fromChatTarget(target))}
    onOpenSettings={env === "local" ? onOpenSettings : undefined}
  />;
}
