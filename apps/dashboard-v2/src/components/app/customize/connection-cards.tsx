import { useState } from "react";
import { Check } from "@/components/icons";
import { ConnectDialog } from "@/components/app/customize/connect-dialog";
import { CustomizeListMessage, CustomizeSection, matchesCustomizeSearch } from "@/components/app/customize/customize-list";
import { BrandLogo, LogoTile } from "@/components/app/customize/mcp-icon";
import { STORE_BUTTON, STORE_CARD, STORE_GRID } from "@/components/app/customize/store-tab";
import { customizeChanged } from "@/hooks/use-customize-refresh";
import { useConnectors } from "@/hooks/use-connectors";
import { CONNECTION_CATALOG, savedConnection, type CatalogConnection } from "@/lib/connection-catalog";
import type { DashboardSkill } from "@/lib/api";
import type { Brand } from "@/lib/brand";
import { t } from "@amadeus/chat-core/i18n";

interface CardProps { name: string; brand: Brand; about: string; access: string; connected: boolean; expired?: boolean; busy?: boolean; waiting?: boolean; warning?: string | null; onConnect: () => void }

function Card({ name, brand, about, access, connected, expired, busy, waiting, warning, onConnect }: CardProps) {
  return <li className={STORE_CARD} data-connection-card="">
    <LogoTile><BrandLogo brand={brand} size={22} /></LogoTile>
    <div className="min-w-0 flex-1">
      <div className="flex min-h-7 items-center justify-between gap-3">
        <span className="min-w-0 truncate text-[14px] font-medium leading-5 text-foreground">{name}</span>
        {connected ? <span className="inline-flex shrink-0 items-center gap-1 text-[12px] font-medium text-success"><Check aria-hidden="true" size={13} />{t("Kurulu")}</span>
          : <button aria-label={expired ? t("{name}: Yeniden giriş yap", { name }) : t("{name}: Bağla", { name })} className={STORE_BUTTON} disabled={busy || waiting} onClick={onConnect} type="button">{busy ? t("Bağlanıyor…") : expired ? t("Yeniden giriş yap") : t("Bağla")}</button>}
      </div>
      <p className="mt-1 line-clamp-2 text-[13px] leading-[18px] text-muted-foreground">{about}</p>
      <p className={`mt-1.5 truncate text-[12px] leading-4 ${warning ? "text-warning" : "text-text-dim"}`}>{warning ?? access}</p>
    </div>
  </li>;
}

function accessText({ key, note, signIn }: CatalogConnection): string {
  if (signIn) return t("Tarayıcıda giriş yaparsın");
  if (note) return t("Uygulaması açık olmalı");
  return !key || key.optional ? t("Anahtar gerekmez") : t("Anahtar ister");
}

/** Well-known services to connect, each with its own logo. `limit` shows the first few, those not connected yet first. */
export function ConnectionCards({ query, limit, onShowAll }: { query: string; limit?: number; onShowAll?: () => void }) {
  const { skills, status, gmail, gmailConnecting, gmailConnectWarning, connectGmail } = useConnectors("local", { check: false });
  const [picked, setPicked] = useState<{ item: CatalogConnection; again?: DashboardSkill } | null>(null);
  const mail = gmail?.kind === "ready" ? gmail.value : null;
  const cards: CardProps[] = [
    ...(mail?.client_ready ? [{ name: "Gmail", brand: "gmail", about: t("Postalarını okur, arar ve yazar"), access: t("Google hesabınla giriş yaparsın"), connected: mail.connected, busy: gmailConnecting, warning: gmailConnectWarning, onConnect: () => void connectGmail() }] : []),
    ...CONNECTION_CATALOG.map((item) => {
      const saved = savedConnection(item, skills);
      const expired = saved?.connection?.oauth === "expired";
      return { name: item.name, brand: item.brand, about: item.about, access: accessText(item), connected: Boolean(saved) && !expired, expired,
        warning: expired ? t("Girişin süresi doldu") : null, waiting: status !== "ready", onConnect: () => setPicked({ item, again: expired ? saved : undefined }) };
    }),
  ];
  const found = cards.filter((card) => matchesCustomizeSearch(query, card.name, card.about));
  const short = limit !== undefined && !query.trim();
  const shown = short ? [...found].sort((a, b) => Number(a.connected) - Number(b.connected)).slice(0, limit) : found;
  return <>
    <CustomizeSection action={short && found.length > shown.length && onShowAll ? <button className="text-[13px] font-medium text-muted-foreground hover:text-foreground" onClick={onShowAll} type="button">{t("Tümünü gör")}</button> : undefined} count={found.length} title={t("Bağlantılar")}>
      {shown.length === 0 ? <CustomizeListMessage>{t("Sonuç yok")}</CustomizeListMessage> : <ul className={STORE_GRID}>{shown.map((card) => <Card key={card.name} {...card} />)}</ul>}
    </CustomizeSection>
    <ConnectDialog again={picked?.again} item={picked?.item ?? null} onClose={() => setPicked(null)} onSaved={customizeChanged} />
  </>;
}
