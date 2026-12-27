import { useEffect, useMemo, useState } from "react";
import { Check, ChevronRight, LoaderCircle, Package } from "@/components/icons";
import { EmptyState } from "@/components/app/empty-state";
import { CustomizeListError, CustomizeListMessage, CustomizeSection } from "@/components/app/customize/customize-list";
import { BrandLogo, LogoTile } from "@/components/app/customize/mcp-icon";
import { PluginInstallDialog } from "@/components/app/customize/plugin-install-dialog";
import { PluginMarketplaces } from "@/components/app/customize/plugin-marketplaces";
import { errorMessage } from "@/components/app/customize/skill-dialog";
import { customizeChanged } from "@/hooks/use-customize-refresh";
import { usePluginMarketplaces } from "@/hooks/use-plugin-marketplaces";
import { brandOf } from "@/lib/brand";
import { categoryLabel, hasList, storeCategories, storeItems, SUGGESTED_LISTS, type StoreItem } from "@/lib/plugin-store";
import { t, tServer } from "@amadeus/chat-core/i18n";

const PAGE = 24;
export const STORE_BUTTON = "inline-flex h-7 shrink-0 items-center gap-1.5 rounded-lg border border-[var(--customize-border)] px-3 text-[12px] font-semibold text-foreground hover:bg-[var(--settings-selected)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-40";
export const STORE_CARD = "flex min-w-0 gap-3 rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-4";
export const STORE_GRID = "grid grid-cols-[repeat(auto-fill,minmax(min(100%,270px),1fr))] gap-3";
const SELECT = "h-8 max-w-[180px] rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-2.5 text-[12px] text-foreground";
// One quiet colour per name, so a long grid of plugins without pictures can still be told apart.
const HUES = [205, 160, 28, 265, 340, 95, 48, 230];

function Mark({ name }: { name: string }) {
  let sum = 0;
  for (const char of name) sum += char.codePointAt(0)!;
  const hue = HUES[sum % HUES.length]!;
  return <span aria-hidden="true" className="flex size-9 shrink-0 items-center justify-center rounded-lg text-[15px] font-semibold" style={{ background: `hsl(${hue} 32% 22%)`, color: `hsl(${hue} 60% 80%)` }}>
    {name.replace(/[^\p{L}\p{N}]/gu, "").charAt(0).toUpperCase() || "?"}
  </span>;
}

function Card({ item, showList, onInstall }: { item: StoreItem; showList: boolean; onInstall: () => void }) {
  const { entry, list } = item;
  const about = [entry.category && categoryLabel(entry.category), showList && list.name, entry.version].filter(Boolean).join(" · ");
  // A logo vouches for who made it, so only the lists offered here get them; anyone else's "github" stays a letter.
  const brand = SUGGESTED_LISTS.some((one) => hasList([list], one.source)) ? brandOf(entry.name) : null;
  return <li className={STORE_CARD} data-list-entry="">
    {brand ? <LogoTile><BrandLogo brand={brand} size={22} /></LogoTile> : <Mark name={entry.name} />}
    <div className="min-w-0 flex-1">
      <div className="flex min-h-7 items-center justify-between gap-3">
        <span className="min-w-0 truncate text-[14px] font-medium leading-5 text-foreground" title={entry.name}>{entry.name}</span>
        {entry.status === "kurulu" && <span className="inline-flex shrink-0 items-center gap-1 text-[12px] font-medium text-success"><Check aria-hidden="true" size={13} />{entry.covered_by ? t("Kurulu ({coveredby} ile)", { coveredby: entry.covered_by }) : t("Kurulu")}</span>}
        {entry.status === "kurulabilir" && <button aria-label={t("{entryName}: Kur…", { entryName: entry.name })} className={STORE_BUTTON} onClick={onInstall} type="button">{t("Kur…")}</button>}
      </div>
      {entry.description && <p className="mt-1 line-clamp-2 text-[13px] leading-[18px] text-muted-foreground" title={entry.description}>{entry.description}</p>}
      {entry.status === "desteklenmiyor" && <p className="mt-1 text-[12px] leading-4 text-warning">{t("Burada kurulamaz{part}", { part: entry.reason ? `: ${tServer(entry.reason)}` : "" })}</p>}
      {about && <p className="mt-1.5 truncate text-[12px] leading-4 text-text-dim">{about}</p>}
    </div>
  </li>;
}

function Suggested({ source }: { source: ReturnType<typeof usePluginMarketplaces> }) {
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const offers = SUGGESTED_LISTS.filter((offer) => !hasList(source.lists, offer.source));
  if (offers.length === 0) return null;
  const add = async (address: string) => {
    setBusy(address);
    setError(null);
    try { await source.add(address); } catch (cause) { setError(errorMessage(cause)); } finally { setBusy(null); }
  };
  return <section aria-label={t("Önerilen listeler")} className="mt-6">
    <h2 className="text-[14px] font-semibold leading-5 text-foreground">{t("Önerilen listeler")}</h2>
    <p className="mt-0.5 text-[13px] leading-5 text-muted-foreground">{t("Bu listeler GitHub'da herkese açık. Eklemek yalnız listeyi indirir, hiçbir şey kurmaz.")}</p>
    <ul className="mt-3 grid grid-cols-[repeat(auto-fit,minmax(min(100%,220px),1fr))] gap-3">
      {offers.map((offer) => <li className="flex min-w-0 flex-col rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-4" key={offer.source}>
        <p className="text-[14px] font-medium leading-5 text-foreground">{offer.name}</p>
        <p className="text-[12px] leading-4 text-text-dim">{offer.owner}</p>
        <p className="mt-2 flex-1 text-[13px] leading-[18px] text-muted-foreground">{offer.description}</p>
        <button aria-label={t("{offerName}: Listeyi ekle", { offerName: offer.name })} className={`${STORE_BUTTON} mt-3 self-start`} disabled={busy !== null} onClick={() => void add(offer.source)} type="button">
          {busy === offer.source && <LoaderCircle aria-hidden="true" className="size-3 animate-spin" />}{busy === offer.source ? t("Ekleniyor…") : t("Listeyi ekle")}
        </button>
      </li>)}
    </ul>
    {error && <p className="mt-2 text-[13px] text-warning" role="alert">{error}</p>}
  </section>;
}

// Every plugin of every list the person added, in one grid. Reading it is local; only adding or refreshing a
// list and "Kur…" (a review first) reach the network.
export function StoreTab({ query }: { query: string }) {
  const source = usePluginMarketplaces();
  const { lists, refresh, status } = source;
  const [listId, setListId] = useState<string | null>(null);
  const [category, setCategory] = useState<string | null>(null);
  const [unsupported, setUnsupported] = useState(false);
  const [count, setCount] = useState(PAGE);
  const [installing, setInstalling] = useState<StoreItem | null>(null);
  // A list that was removed takes its filter with it.
  const pickedList = lists.some((list) => list.id === listId) ? listId : null;
  const categories = useMemo(() => storeCategories(lists, pickedList), [lists, pickedList]);
  const pickedCategory = category !== null && categories.includes(category) ? category : null;
  const { items, hidden } = useMemo(() => storeItems(lists, { query, listId: pickedList, category: pickedCategory, unsupported }),
    [lists, query, pickedList, pickedCategory, unsupported]);
  const [sources, setSources] = useState(false);
  // Open while there is nothing to browse, and still open after the first list arrives, so a second one can be added.
  useEffect(() => { if (status === "ready" && lists.length === 0) setSources(true); }, [lists.length, status]);
  const pick = (change: () => void) => { change(); setCount(PAGE); };

  if (status === "loading") return <CustomizeListMessage>{t("Yükleniyor…")}</CustomizeListMessage>;
  if (status === "error") return <CustomizeListError onRetry={() => void refresh()}>{t("Mağaza yüklenemedi.")}</CustomizeListError>;

  return <>
    {lists.length === 0 ? <EmptyState icon={Package} title={t("Botlarına yeni yetenekler ekle")}>
      {t("Eklenti, botlara hazır beceriler ve komutlar kazandıran bir pakettir. Aşağıdan bir liste ekleyince içindeki eklentiler burada görünür; kurmadan önce içinde ne olduğunu gösteririz.")}
    </EmptyState> : <CustomizeSection count={items.length} title={t("Hazır beceriler")} action={<div className="flex flex-wrap justify-end gap-2">
      {categories.length > 1 && <select aria-label={t("Konu")} className={SELECT} onChange={(event) => pick(() => setCategory(event.target.value || null))} value={pickedCategory ?? ""}>
        <option value="">{t("Bütün konular")}</option>
        {categories.map((name) => <option key={name} value={name}>{name}</option>)}
      </select>}
      {lists.length > 1 && <select aria-label={t("Liste")} className={SELECT} onChange={(event) => pick(() => setListId(event.target.value || null))} value={pickedList ?? ""}>
        <option value="">{t("Bütün listeler")}</option>
        {lists.map((list) => <option key={list.id} value={list.id}>{list.name}</option>)}
      </select>}
    </div>}>
      {items.length === 0 ? <CustomizeListMessage>{query.trim() ? t("Sonuç yok") : t("Listede eklenti yok.")}</CustomizeListMessage>
        : <ul className={STORE_GRID}>
          {items.slice(0, count).map((item) => <Card item={item} key={`${item.list.id}:${item.entry.name}:${item.entry.status}`} onInstall={() => setInstalling(item)} showList={lists.length > 1 && pickedList === null} />)}
        </ul>}
      <div className="mt-3 flex flex-wrap items-center gap-2">
        {items.length > count && <button className={STORE_BUTTON} onClick={() => setCount((value) => value + PAGE)} type="button">{t("{itemsLength} eklenti daha göster", { itemsLength: items.length - count })}</button>}
        {(hidden > 0 || unsupported) && <button className="h-7 text-[12px] text-text-dim hover:text-foreground" onClick={() => setUnsupported((value) => !value)} type="button">
          {unsupported ? t("Kurulamayanları gizle") : t("Burada kurulamayan {hidden} eklentiyi göster", { hidden })}
        </button>}
      </div>
    </CustomizeSection>}
    {lists.length > 0 && <button aria-expanded={sources} className="mt-8 inline-flex h-8 items-center gap-1.5 text-[13px] font-medium text-muted-foreground hover:text-foreground" onClick={() => setSources((open) => !open)} type="button">
      <ChevronRight aria-hidden="true" className={`transition-transform ${sources ? "rotate-90" : ""}`} size={14} />{t("Listeleri yönet")}
    </button>}
    {(sources || source.syncError) && <><Suggested source={source} /><PluginMarketplaces source={source} /></>}
    <PluginInstallDialog
      listed={installing ? { marketplace_id: installing.list.id, plugin: installing.entry.name } : undefined}
      onInstalled={async () => { await refresh(); customizeChanged(); }}
      onOpenChange={(open) => { if (!open) setInstalling(null); }}
      open={installing !== null}
    />
  </>;
}
