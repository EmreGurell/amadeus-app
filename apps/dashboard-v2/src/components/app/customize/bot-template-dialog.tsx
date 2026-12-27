import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { botPortrait } from "@/lib/bot-portraits";
import { BOT_TEMPLATES } from "@/lib/bot-templates";
import type { AgentEditorRoute } from "@/components/app/customize/types";
import { t } from "@amadeus/chat-core/i18n";

const CARD_CLASS = "flex min-w-0 items-start gap-3 rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-3.5 text-left transition-colors hover:bg-[var(--settings-selected)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring";

function Portrait({ agentId }: { agentId: string }) {
  return <img alt="" className="size-14 shrink-0 rounded-lg object-cover" draggable={false} src={botPortrait(agentId)} />;
}

export function BotTemplateDialog({ open, onOpenChange, onChoose }: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onChoose: (editor: AgentEditorRoute) => void;
}) {
  const choose = (editor: AgentEditorRoute) => {
    onOpenChange(false);
    onChoose(editor);
  };
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t("Bot ekle")}</DialogTitle>
          <DialogDescription>{t("Hazır bir rolle başla ya da boş bir bot oluştur. Kaydetmeden önce her şeyi değiştirebilirsin.")}</DialogDescription>
        </DialogHeader>
        <div className="grid gap-2.5 sm:grid-cols-2">
          {BOT_TEMPLATES.map((template) => (
            <button className={CARD_CLASS} key={template.id} onClick={() => choose({ mode: "create", template: template.id })} type="button">
              <Portrait agentId={template.agentId} />
              <span className="flex min-w-0 flex-col gap-1">
                <span className="text-[13px] font-semibold text-foreground">{template.name}</span>
                <span className="text-[13px] leading-4 text-muted-foreground">{template.summary}</span>
                <span className="mt-1 text-[12px] text-text-dim">{template.wanted.map((item) => item.label).join(" · ")}</span>
              </span>
            </button>
          ))}
          <button className={CARD_CLASS} onClick={() => choose({ mode: "create" })} type="button">
            <Portrait agentId="new-agent" />
            <span className="flex min-w-0 flex-col gap-1">
              <span className="text-[13px] font-semibold text-foreground">{t("Boş bot")}</span>
              <span className="text-[13px] leading-4 text-muted-foreground">{t("Ne yapacağını kendin yazarsın.")}</span>
            </span>
          </button>
        </div>
      </DialogContent>
    </Dialog>
  );
}
