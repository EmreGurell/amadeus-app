import { LOCAL_ENV, useServers, type ServerList } from "@/lib/connection-client";
import { t } from "@amadeus/chat-core/i18n";

// A server can be used while it is saved and signed in. Until the list is known it is not called gone.
export function environmentUsable(list: ServerList | null, env: string): boolean {
  if (env === LOCAL_ENV || !list) return true;
  return list.servers.some((server) => server.id === env && server.signed_in);
}

// "Bu bilgisayar" plus the signed-in servers. Nothing to choose with this computer alone, so then it draws nothing.
export function EnvironmentSelect({ env, onChange, label, disabled = false }: {
  env: string;
  onChange: (env: string) => void;
  label: string;
  disabled?: boolean;
}) {
  const { list } = useServers();
  if (env === LOCAL_ENV && !list?.servers.some((server) => server.signed_in)) return null;
  return <label className="shrink-0 text-[13px] text-muted-foreground">{t("Ortam")}{" "}
    <select aria-label={label} className="ml-2 h-8 rounded-lg border border-[var(--customize-border)] bg-[var(--bg-panel)] px-2 text-foreground" disabled={disabled} value={env} onChange={(event) => onChange(event.target.value)}>
      <option value={LOCAL_ENV}>{t("Bu bilgisayar")}</option>
      {list?.servers.filter((server) => server.signed_in || server.id === env).map((server) => <option key={server.id} value={server.id}>{server.name}{server.signed_in ? "" : t(" (giriş gerekli)")}</option>)}
      {env !== LOCAL_ENV && !list?.servers.some((server) => server.id === env) && <option value={env}>{t("Sunucu (kullanılamıyor)")}</option>}
    </select>
  </label>;
}
