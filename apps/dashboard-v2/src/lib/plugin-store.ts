import { matchesCustomizeSearch } from "@/components/app/customize/customize-list";
import type { PluginMarketplace, PluginMarketplaceEntry } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

export interface StoreItem {
  list: PluginMarketplace;
  entry: PluginMarketplaceEntry;
}

export interface StoreFilter {
  query: string;
  listId: string | null;
  category: string | null;
  unsupported: boolean;
}

/** Well-known public lists, offered while there is none. Offering one fetches nothing; "Ekle" does. */
export const SUGGESTED_LISTS: { source: string; name: string; owner: string; description: string }[] = [
  { source: "https://github.com/anthropics/claude-plugins-official", name: t("Claude eklentileri"), owner: "anthropics", description: t("Anthropic'in derlediği geniş liste: geliştirme, tasarım, veritabanı, güvenlik ve daha fazlası.") },
  { source: "https://github.com/anthropics/skills", name: t("Belge becerileri"), owner: "anthropics", description: t("Word, Excel, PowerPoint ve PDF dosyalarıyla çalışmayı öğreten beceriler.") },
  { source: "https://github.com/obra/superpowers-marketplace", name: "Superpowers", owner: "obra", description: t("Planlama, hata ayıklama ve yazma için denenmiş çalışma yöntemleri.") },
];

const CATEGORY_LABELS: Record<string, string> = {
  development: t("Geliştirme"), productivity: t("Verimlilik"), security: t("Güvenlik"), design: t("Tasarım"), database: t("Veritabanı"),
  deployment: t("Yayınlama"), monitoring: t("İzleme"), testing: t("Test"), learning: t("Öğrenme"), documentation: t("Belgeler"),
  workflows: t("İş akışları"), workflow: t("İş akışları"), automation: t("Otomasyon"), data: t("Veri"), infrastructure: t("Altyapı"), operations: t("İşletim"),
  languages: t("Diller"), business: t("İş"), marketing: t("Pazarlama"), finance: t("Finans"), location: t("Konum"), math: t("Matematik"), migration: t("Taşıma"),
  quality: t("Kalite"), utilities: t("Araçlar"), "ai-ml": t("Yapay zekâ"), ai: t("Yapay zekâ"), api: "API", accessibility: t("Erişilebilirlik"),
};

export function categoryLabel(category: string): string {
  return CATEGORY_LABELS[category] ?? category.charAt(0).toUpperCase() + category.slice(1);
}

/** The names of the categories in use, the fullest first. Two spellings of one category ("workflow", "workflows") are one. */
export function storeCategories(lists: readonly PluginMarketplace[], listId: string | null): string[] {
  const count = new Map<string, number>();
  for (const list of lists) {
    if (listId !== null && list.id !== listId) continue;
    for (const entry of list.plugins) {
      if (!entry.category || entry.status === "desteklenmiyor") continue;
      const label = categoryLabel(entry.category);
      count.set(label, (count.get(label) ?? 0) + 1);
    }
  }
  return [...count].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0])).map(([category]) => category);
}

export function storeItems(lists: readonly PluginMarketplace[], filter: StoreFilter): { items: StoreItem[]; hidden: number } {
  const items: StoreItem[] = [];
  let hidden = 0;
  for (const list of lists) {
    if (filter.listId !== null && list.id !== filter.listId) continue;
    for (const entry of list.plugins) {
      if (filter.category !== null && (!entry.category || categoryLabel(entry.category) !== filter.category)) continue;
      if (!matchesCustomizeSearch(filter.query, entry.name, entry.description)) continue;
      if (entry.status === "desteklenmiyor" && !filter.unsupported) { hidden++; continue; }
      items.push({ list, entry });
    }
  }
  return { items, hidden };
}

/** Whether a suggested list is already there, whatever way its address was typed. */
export function hasList(lists: readonly PluginMarketplace[], source: string): boolean {
  const plain = (value: string) => value.toLowerCase().replace(/\.git$/, "").replace(/\/+$/, "");
  return lists.some((list) => plain(list.source_url) === plain(source));
}
