import { useState } from "react";
import { MoreHorizontal } from "@/components/icons";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { ConfirmDialog } from "@/components/app/confirm-dialog";
import { mcpIcon } from "@/components/app/customize/mcp-icon";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import type { DashboardSkill } from "@/lib/api";
import { appName } from "@/lib/bot-behavior";
import { botRoleFor, botTitleFor } from "@/lib/bot-roles";
import { t } from "@amadeus/chat-core/i18n";

const MAX_APP_LOGOS = 5;

function errorMessage(error: unknown): string {
  return error instanceof Error && error.message ? error.message : t("İşlem başarısız oldu.");
}

export function connectedApps(agent: Pick<AdminAgent, "skill_ids">, skills: readonly DashboardSkill[]): DashboardSkill[] {
  return agent.skill_ids.flatMap((id) => skills.find((skill) => skill.id === id && skill.type === "mcp") ?? []);
}

export function BotCard({ agent, apps, onOpen, onTalk, onSettings, onToggle, onRemove }: {
  agent: AdminAgent;
  apps: DashboardSkill[];
  onOpen: () => void;
  onTalk: () => void;
  onSettings: () => void;
  onToggle: (enabled: boolean) => Promise<void>;
  onRemove: () => Promise<void>;
}) {
  const [confirmRemove, setConfirmRemove] = useState(false);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const { summary } = botRoleFor(agent);
  const { title, subtitle } = botTitleFor(agent);
  const shown = apps.slice(0, MAX_APP_LOGOS);
  const hidden = apps.slice(MAX_APP_LOGOS);
  const off = agent.disabled;

  async function run(action: () => Promise<void>, onDone?: () => void) {
    setPending(true);
    setError(null);
    try {
      await action();
      onDone?.();
    } catch (cause) {
      setError(errorMessage(cause));
    } finally {
      setPending(false);
    }
  }

  return (
    <article
      className="relative flex min-w-0 cursor-pointer flex-col gap-3 rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-4 transition-colors hover:bg-[var(--settings-selected)] focus-within:ring-1 focus-within:ring-ring"
      data-bot-card={agent.id}
      data-bot-off={off ? "" : undefined}
      onClick={onOpen}
    >
      <div className="flex items-start gap-3">
        <div className={`shrink-0 ${off ? "opacity-50" : ""}`}><AgentAvatar agent={agent} size={64} /></div>
        <div className={`min-w-0 flex-1 ${off ? "opacity-60" : ""}`}>
          <div className="flex items-center gap-2">
            <button className="block min-w-0 truncate text-left text-[14px] leading-[18px] font-semibold text-foreground focus-visible:outline-none focus-visible:underline" type="button">{title}</button>
            {off && <span className="shrink-0 rounded-full border border-[var(--customize-border)] px-1.5 text-[12px] leading-4 text-muted-foreground">{t("Kapalı")}</span>}
          </div>
          {subtitle && <p className="truncate text-[12px] leading-4 text-muted-foreground">{subtitle}</p>}
          <p className="mt-1 line-clamp-3 text-[13px] leading-4 text-muted-foreground">{summary}</p>
        </div>
        <div className="flex shrink-0 items-center" onClick={(event) => event.stopPropagation()}>
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <button aria-label={t("{title} menüsü", { title })} className="flex size-6 items-center justify-center rounded-md text-text-dim hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring" type="button">
                <MoreHorizontal aria-hidden="true" size={18} strokeWidth={1.5} />
              </button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-32 min-w-32">
              {!off && <DropdownMenuItem className="text-[13px]" disabled={pending} onSelect={onTalk}>{t("Konuş")}</DropdownMenuItem>}
              <DropdownMenuItem className="text-[13px]" disabled={pending} onSelect={onSettings}>{t("Ayarlar")}</DropdownMenuItem>
              <DropdownMenuItem className="text-[13px]" disabled={pending} onSelect={() => void run(() => onToggle(off))}>{off ? t("Aç") : t("Kapat")}</DropdownMenuItem>
              <DropdownMenuItem className="text-[13px]" disabled={pending} onSelect={() => setConfirmRemove(true)} variant="destructive">{t("Sil")}</DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
          <ConfirmDialog
            busy={pending}
            cancelLabel={t("Vazgeç")}
            confirmLabel={t("Sil")}
            description={t("“{title}” kaldırılsın mı? Bu işlem geri alınamaz.", { title })}
            error={error}
            onCancel={() => { if (!pending) setConfirmRemove(false); }}
            onConfirm={() => void run(onRemove, () => setConfirmRemove(false))}
            onOpenChange={(open) => { if (!open && !pending) setConfirmRemove(false); }}
            open={confirmRemove}
            title={t("Kaldır")}
          />
        </div>
      </div>
      <div className="mt-auto flex min-h-8 items-center justify-between gap-3">
        <div className={`flex min-w-0 items-center gap-1.5 ${off ? "opacity-60" : ""}`}>
          {apps.length === 0 ? <span className="text-[12px] text-text-dim">{t("Bağlı uygulama yok")}</span> : <>
            {shown.map((skill) => (
              <span aria-label={appName(skill)} className="flex size-6 items-center justify-center rounded-md bg-white text-[color:var(--primary-foreground)]" key={skill.id} role="img" title={appName(skill)}>
                {mcpIcon(skill, 14)}
              </span>
            ))}
            {hidden.length > 0 && <span className="text-[12px] text-muted-foreground" title={hidden.map((skill) => appName(skill)).join(", ")}>+{hidden.length}</span>}
          </>}
        </div>
        <button
          className="inline-flex h-8 shrink-0 items-center rounded-lg bg-[var(--customize-primary)] px-4 text-[13px] font-semibold text-[var(--customize-primary-ink)] hover:opacity-90 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50"
          disabled={pending}
          onClick={(event) => { event.stopPropagation(); if (off) void run(() => onToggle(true)); else onTalk(); }}
          type="button"
        >{off ? t("Aç") : t("Konuş")}</button>
      </div>
      {error && !confirmRemove && <p className="text-[12px] leading-4 text-warning" role="status">{error}</p>}
    </article>
  );
}
