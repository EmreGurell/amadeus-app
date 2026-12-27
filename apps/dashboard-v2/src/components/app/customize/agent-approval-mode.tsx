import { useId } from "react";
import { AgentField, AgentNotice } from "@/components/app/customize/agent-dialog-ui";
import type { AgentForm } from "@/components/app/customize/agent-dialog-types";
import { t } from "@amadeus/chat-core/i18n";

export const APPROVAL_MODES: { id: AgentForm["approvalMode"]; label: string; detail: string }[] = [
  { id: "ask", label: t("Her seferinde sor"), detail: t("Yazma, komut ve çalışma klasörü dışındaki erişimlerin hepsi izin kartı açar. \"Her zaman izin ver\" dediklerin listede kalır.") },
  { id: "auto_risky", label: t("Benim için onayla"), detail: t("Çalışma klasöründeki düzenleme ve sıradan komutlar sorulmadan çalışır; riskli komutlar ve klasör dışı yazma sorulur. Engelli komutlar her zaman engelli.") },
  { id: "full_auto", label: t("Tam otomatik"), detail: t("Engelli komutlar dışında komutlar ve klasör dışı okuma/yazma dahil her şey sorulmadan çalışır. Yalnız güvendiğin çalışma klasörlerinde kullan.") },
];

export function AgentApprovalMode({ form, onChange }: { form: AgentForm; onChange: (form: AgentForm) => void }) {
  const groupName = useId();
  return <section className="grid gap-4">
    <AgentField label={t("Varsayılan onay modu")} mode="group">
      <div aria-label={t("Varsayılan onay modu")} className="grid gap-2" role="radiogroup">
        {APPROVAL_MODES.map((option) => <label className={`flex cursor-pointer items-start gap-3 rounded-lg border px-3 py-2.5 ${form.approvalMode === option.id
          ? "border-[1.5px] border-[var(--customize-accent)] bg-[var(--customize-panel)]"
          : "border-[var(--customize-divider)] hover:bg-white/[0.025]"}`} key={option.id}>
          <input aria-label={option.label} checked={form.approvalMode === option.id}
            className="mt-0.5 size-3.5 shrink-0 accent-[var(--customize-accent)]"
            name={groupName} onChange={() => onChange({ ...form, approvalMode: option.id })} type="radio" value={option.id} />
          <span className="grid min-w-0 gap-1">
            <span className="text-[13px] font-medium text-foreground">{option.label}</span>
            <span className="text-[13px] font-normal leading-5 text-muted-foreground">{option.detail}</span>
          </span>
        </label>)}
      </div>
    </AgentField>
    <p className="text-[12px] leading-4 text-[var(--customize-hint)]">{t("Bir sohbette, mesaj kutusunun altından başkasını seçebilirsin. Bot başka bir botun yardımcısı olarak çalışırken buradaki seçim geçerlidir.")}</p>
    {form.approvalMode === "full_auto" && <AgentNotice warning>{t("Bu bot istediği komutu sormadan çalıştırır. Engelli komutlar (kök dizini silme, disk biçimlendirme, indirilen betiği çalıştırma) yine reddedilir; bu bir güvenlik duvarı değil, kaza önleyicidir.")}</AgentNotice>}
  </section>;
}
