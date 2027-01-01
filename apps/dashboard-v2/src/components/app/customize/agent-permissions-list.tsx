import { useBotEnvironment } from "@/components/app/customize/bot-environment";
import { permissionLabel } from "@/lib/permission-label";
import { useConfirm } from "@/components/app/confirm-dialog";
import { Spinner } from "@/components/ui/spinner";
import { permissionKey, useAgentPermissions, type AgentPermission } from "@/hooks/use-agent-permissions";
import { locale, t } from "@amadeus/chat-core/i18n";

const dateFormat = new Intl.DateTimeFormat(locale(), { day: "numeric", month: "short" });

function grantedOn(value: string): string {
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? "" : dateFormat.format(date);
}

function PermissionRow({ entry, busy, onRevoke }: { entry: AgentPermission; busy: boolean; onRevoke: () => void }) {
  return <li className="flex min-w-0 items-start gap-3">
    <div className="min-w-0 flex-1">
      <p className="truncate font-mono text-[13px] text-foreground" title={permissionLabel(entry.signature)}>{permissionLabel(entry.signature)}</p>
      {entry.summary && <p className="mt-0.5 truncate text-[13px] text-text-dim" title={entry.summary}>{entry.summary}</p>}
    </div>
    <span className="shrink-0 pt-0.5 text-[13px] text-text-dim">{grantedOn(entry.granted_at)}</span>
    <button className="shrink-0 pt-0.5 text-[13px] text-muted-foreground hover:text-foreground disabled:opacity-40"
      disabled={busy} onClick={onRevoke} type="button">{t("Kaldır")}</button>
  </li>;
}

function Group({ title, hint, entries, revoking, onRevoke }: {
  title: string; hint?: string; entries: AgentPermission[]; revoking: string | null; onRevoke: (entry: AgentPermission) => void;
}) {
  if (entries.length === 0) return null;
  return <div className="grid gap-3">
    <div><h4 className="text-[13px] font-medium text-muted-foreground">{title}</h4>{hint && <p className="mt-1 text-[13px] text-text-dim">{hint}</p>}</div>
    <ul className="grid gap-3">
      {entries.map((entry) => <PermissionRow busy={revoking === permissionKey(entry)} entry={entry}
        key={permissionKey(entry)} onRevoke={() => onRevoke(entry)} />)}
    </ul>
  </div>;
}

export function AgentPermissionsList({ agentId, agentName }: { agentId: string | null; agentName: string }) {
  const permissions = useAgentPermissions(agentId, useBotEnvironment().env);
  const confirm = useConfirm();
  if (!agentId) return null;

  const own = permissions.entries.filter((entry) => entry.agent_id !== "");
  const global = permissions.entries.filter((entry) => entry.agent_id === "");

  const revoke = async (entry: AgentPermission) => {
    const everyone = entry.agent_id === "";
    const accepted = await confirm({
      title: t("Kalıcı izin kaldırılsın mı?"),
      description: <>
        <span className="font-mono">{permissionLabel(entry.signature)}</span>{" "}{t("için verilen izin kaldırılır.{part} Sonraki seferde izin yeniden sorulur.", { part: everyone ? t(" Bu kayıt tüm botlar için geçerli, hepsinde kalkar.") : "" })}
      </>,
      confirmLabel: t("Kaldır"),
      destructive: true,
    });
    if (accepted) await permissions.revoke(entry);
  };

  return <section className="grid gap-5">
    <div>
      <h3 className="text-[13px] font-medium text-foreground">{t("Kalıcı izinler")}</h3>
      <p className="mt-1 text-[13px] text-muted-foreground">{t("Bu botun \"Her zaman izin ver\" dediklerin. Kaldırırsan sonraki seferde yine sorar.")}</p>
    </div>
    {permissions.loading && <Spinner aria-label={t("Kalıcı izinler yükleniyor")} />}
    {permissions.error && <p className="text-[13px] text-warning" role="alert">{permissions.error}</p>}
    {!permissions.loading && !permissions.error && permissions.entries.length === 0
      && <p className="text-[13px] text-text-dim">{t("Henüz kalıcı izin yok. Bir izin kartında \"Her zaman izin ver\"i seçince burada görünür.")}</p>}
    <Group entries={own} onRevoke={(entry) => { void revoke(entry); }} revoking={permissions.revoking} title={t("{agentName} için", { agentName: agentName || agentId })} />
    <Group entries={global} hint={t("Eski kayıtlar, bot seçmeden verilmiş. Her bot için geçerli.")}
      onRevoke={(entry) => { void revoke(entry); }} revoking={permissions.revoking} title={t("Tüm botlar için")} />
  </section>;
}
