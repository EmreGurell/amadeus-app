import { Input } from "@/components/ui/input";
import { AgentField, agentControlClassName } from "@/components/app/customize/agent-dialog-ui";
import type { AgentForm } from "@/components/app/customize/agent-dialog-types";
import { t } from "@amadeus/chat-core/i18n";

export function AgentAdvancedStep({ form, onChange }: {
  form: AgentForm;
  onChange: (form: AgentForm) => void;
}) {
  return (
    <div className="grid gap-4 sm:grid-cols-2">
      <AgentField label={<span className="flex items-center gap-2"><span>{t("Zaman aşımı")}</span><span className="text-[12px] font-normal text-[var(--customize-hint)]">{t("saniye · boş = varsayılan")}</span></span>}>
        <Input className={`${agentControlClassName()} font-mono`} inputMode="numeric" min={1} onChange={(event) => onChange({ ...form, timeoutSeconds: event.target.value })} placeholder="600" step={1} type="number" value={form.timeoutSeconds} />
      </AgentField>
      <AgentField label={<span className="flex items-center gap-2"><span>{t("Azami tur")}</span><span className="text-[12px] font-normal text-[var(--customize-hint)]">{t("yalnız Amadeus motoru")}</span></span>}>
        <Input className={`${agentControlClassName()} font-mono`} inputMode="numeric" min={1} onChange={(event) => onChange({ ...form, maxTurns: event.target.value })} placeholder="40" step={1} type="number" value={form.maxTurns} />
      </AgentField>
      <div className="sm:col-span-2">
        <p className="text-[12px] leading-4 text-[var(--customize-hint)]">{t("Zaman aşımı, bir işin en çok ne kadar süreceğidir. Bir işe özel verilen sınır bunların yerine geçer.")}</p>
      </div>
    </div>
  );
}
