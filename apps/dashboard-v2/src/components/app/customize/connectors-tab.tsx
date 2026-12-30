import { useEffect, useState } from "react";
import { DiscordLogoIcon, GmailLogoIcon } from "@/components/app/icons";
import { mcpIcon } from "@/components/app/customize/mcp-icon";
import { CustomizeListError, CustomizeListMessage, CustomizeSection, matchesCustomizeSearch, ShowMoreRows } from "@/components/app/customize/customize-list";
import { CustomizeCard } from "@/components/app/customize/customize-card";
import { STORE_BUTTON, STORE_GRID } from "@/components/app/customize/store-tab";
import { ConnectorDialog } from "@/components/app/customize/connector-dialog";
import { useConnectors, type ConnectionCheck } from "@/hooks/use-connectors";
import type { DashboardSkill } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

const CONNECTOR_ICON_SIZE = 22;
const GMAIL_TOOLS_SKILL_ID = "gmail-tools";
const GMAIL_RECONNECT_POLL_MS = 4_000;
const GMAIL_RECONNECT_TIMEOUT_MS = 2 * 60 * 1_000;
const GMAIL_RECONNECT_WARNING = t("Bot'ların mail yanıtlaması için yeniden bağlan");

function connectionSummary(connection: DashboardSkill["connection"]): string {
  if (!connection) return t("Bağlantı ayarı bulunamadı");
  if (connection.transport === "stdio") return connection.command || t("stdio bağlantısı");
  if (connection.url) {
    try {
      return new URL(connection.url).host || t("HTTP bağlantısı");
    } catch {
      return t("HTTP bağlantısı");
    }
  }
  return t("HTTP bağlantısı");
}

function mcpSubtitle(skill: DashboardSkill): string {
  return skill.description || connectionSummary(skill.connection);
}

function connectionLabel(check: ConnectionCheck | undefined): { text: string; tone: "success" | "error" | "muted" } {
  if (!check || check === "checking") return { text: t("Kontrol ediliyor"), tone: "muted" };
  if (check === "denied") return { text: t("Giriş gerekiyor"), tone: "error" };
  return check === "connected" ? { text: t("Bağlı"), tone: "success" } : { text: t("Hata"), tone: "error" };
}

/** The connections that are here. `limit` shows the first few and a way to see the rest. */
export function ConnectorsTab({ query, limit }: { query: string; limit?: number }) {
  const {
    skills,
    status,
    connectionChecks,
    gmail,
    gmailConnecting,
    gmailConnectWarning,
    discord,
    toggleActive,
    remove,
    connectGmail,
    disconnectGmail,
    refresh,
  } = useConnectors();
  const [expanded, setExpanded] = useState(false);
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editingSkill, setEditingSkill] = useState<DashboardSkill | undefined>();
  // Not connected they are something to discover, not something that is here. An unreadable state is said.
  const builtIns = [
    { id: "gmail", name: "Gmail", description: t("Postalarını okur, arar ve yazar") },
    { id: "discord", name: "Discord", description: t("Sonuçları seçtiğin Discord kanalına yazar") },
  ].filter(({ id }) => { const state = id === "gmail" ? gmail : discord; return state?.kind === "error" || (state?.kind === "ready" && state.value.connected); });
  // The built-in Gmail row is the account switch; its tools skill stays out of this list.
  const availableSkills = status === "error" ? [] : skills.filter((skill) => skill.id !== GMAIL_TOOLS_SKILL_ID);
  const gmailState = gmail?.kind === "ready" ? gmail.value : null;
  // can_act is absent on an older backend: show nothing then.
  const gmailNeedsReconnect = Boolean(gmailState?.connected) && (gmailState as { can_act?: boolean } | null)?.can_act === false;
  const [reconnecting, setReconnecting] = useState(false);
  useEffect(() => {
    if (!reconnecting) return;
    if (!gmailNeedsReconnect) { setReconnecting(false); return; }
    const timer = window.setInterval(() => { void refresh(); }, GMAIL_RECONNECT_POLL_MS);
    const stop = window.setTimeout(() => setReconnecting(false), GMAIL_RECONNECT_TIMEOUT_MS);
    return () => { window.clearInterval(timer); window.clearTimeout(stop); };
  }, [reconnecting, gmailNeedsReconnect, refresh]);
  const reconnectGmail = async () => { setReconnecting(true); await connectGmail(); };
  const filteredBuiltIns = builtIns.filter((item) => matchesCustomizeSearch(query, item.name, item.description));
  const filteredSkills = availableSkills.filter((skill) => matchesCustomizeSearch(query, skill.name, skill.description));
  const totalCount = builtIns.length + availableSkills.length;
  const visibleCount = expanded || query.trim() ? totalCount : limit ?? totalCount;
  const visibleBuiltIns = filteredBuiltIns.slice(0, visibleCount);
  const visibleSkills = filteredSkills.slice(0, Math.max(0, visibleCount - visibleBuiltIns.length));
  const filteredCount = filteredBuiltIns.length + filteredSkills.length;
  const openEdit = (skill: DashboardSkill) => { setEditingSkill(skill); setDialogOpen(true); };
  const refreshAfterSave = async () => { await refresh(); };

  if (status === "loading") return <CustomizeListMessage>{t("Yükleniyor…")}</CustomizeListMessage>;

  return (
    <>
    <CustomizeSection count={totalCount} title={t("Bağlantılar")}>
      {filteredCount === 0 && status !== "error" ? <CustomizeListMessage>{totalCount === 0 ? t("Henüz bağlantı yok. Keşfet'ten ekleyebilirsin.") : t("Sonuç yok")}</CustomizeListMessage>
        : <>
          <ul className={STORE_GRID}>
          {visibleBuiltIns.map((connector) => {
            if (connector.id === "gmail") {
              const state = gmail?.kind === "ready" ? gmail.value : null;
              const statusText = gmailConnecting ? t("Bağlanıyor…")
                : gmail === null ? t("Kontrol ediliyor") : gmail.kind === "error" ? t("Hata") : state?.connected ? t("Bağlı") : t("Bağlı değil");
              const statusTone = gmailConnecting ? "muted"
                : gmail?.kind === "error" ? "error" : state?.connected ? "success" : "muted";
              const subtitle = gmail === null ? t("Durum kontrol ediliyor")
                : gmail.kind === "error" ? t("Gmail durumu alınamadı")
                  : state?.client_ready ? connector.description : t("Bu kurulumda Gmail bağlantısı hazırlanmamış");
              return <CustomizeCard
                key={connector.id}
                checked={Boolean(state?.connected)}
                confirmToggleOff
                icon={<GmailLogoIcon size={CONNECTOR_ICON_SIZE} />}
                logo
                onToggle={async (enabled) => { if (enabled) await connectGmail(); else await disconnectGmail(); }}
                statusText={statusText}
                statusTone={statusTone}
                subtitle={subtitle}
                title={connector.name}
                toggleDisabled={!state?.client_ready || gmail?.kind !== "ready" || gmailConnecting}
                toggleLabel={t("Gmail bağlantısı")}
                warning={gmailConnectWarning ?? (gmailNeedsReconnect ? GMAIL_RECONNECT_WARNING : undefined)}
              >{gmailNeedsReconnect && <button className={`${STORE_BUTTON} mt-2 self-start`} disabled={gmailConnecting} onClick={() => { void reconnectGmail(); }} type="button">{t("Yeniden bağlan")}</button>}</CustomizeCard>;
            }
            const state = discord?.kind === "ready" ? discord.value : null;
            const statusText = discord === null ? t("Kontrol ediliyor") : discord.kind === "error" ? t("Hata") : state?.connected ? t("Bağlı") : t("Bağlı değil");
            const statusTone = discord?.kind === "error" ? "error" : state?.connected ? "success" : "muted";
            return <CustomizeCard
              icon={<DiscordLogoIcon size={CONNECTOR_ICON_SIZE} />}
              logo
              key={connector.id}
              statusText={statusText}
              statusTone={statusTone}
              subtitle={discord === null ? t("Durum kontrol ediliyor") : discord.kind === "error" ? t("Discord durumu alınamadı") : connector.description}
              title={connector.name}
            />;
          })}
          {visibleSkills.map((skill) => {
                const connection = connectionLabel(connectionChecks[skill.id]);
                const warning = skill.cleanup_failed ? t("Temizlik başarısız") : !skill.gateway_synced ? t("Henüz eşitlenmedi") : undefined;
                return <CustomizeCard
                checked={skill.active}
                icon={mcpIcon(skill, CONNECTOR_ICON_SIZE)}
                logo
                  key={skill.id}
                  onEdit={() => openEdit(skill)}
                  onRemove={() => remove(skill)}
                  onToggle={(active) => toggleActive(skill, active)}
                  statusText={connection.text}
                  statusTone={connection.tone}
                  subtitle={mcpSubtitle(skill)}
                  title={skill.name}
                  toggleLabel={t("{name} etkin", { name: skill.name })}
                  warning={warning}
                >{connectionChecks[skill.id] === "denied" && <button className={`${STORE_BUTTON} mt-2 self-start`} onClick={() => openEdit(skill)} type="button">{t("Giriş yap")}</button>}</CustomizeCard>;
              })}
          </ul>
          {status === "error" && <CustomizeListError onRetry={() => void refresh()}>{t("Bağlantılar yüklenemedi.")}</CustomizeListError>}
          <ShowMoreRows expanded={expanded && !query.trim() && limit !== undefined && totalCount > limit} onToggle={() => setExpanded((value) => !value)} remaining={filteredCount - visibleBuiltIns.length - visibleSkills.length} />
      </>}
    </CustomizeSection>
    <ConnectorDialog onOpenChange={setDialogOpen} onSaved={refreshAfterSave} open={dialogOpen} skill={editingSkill} />
    </>
  );
}
