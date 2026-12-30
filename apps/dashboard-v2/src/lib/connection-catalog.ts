import type { DashboardSkill, SkillConnection } from "@/lib/api";
import type { Brand } from "@/lib/brand";
import { t } from "@amadeus/chat-core/i18n";

export interface CatalogConnection {
  id: string;
  name: string;
  brand: Brand;
  about: string;
  connection: SkillConnection;
  /** The key the service asks for; without it the connection works as it is. */
  key?: { url: string; hint: string; optional?: boolean; env?: string; /** The key goes to another connection of the same service. */ connection?: SkillConnection };
  /** The service signs a person in in the browser; the key is then only the other way. */
  signIn?: boolean;
  /** Something the person must have open or know before it works. */
  note?: string;
}

const http = (url: string): SkillConnection => ({ transport: "http", url });
const npx = (...args: string[]): SkillConnection => ({ transport: "stdio", command: "npx", args: ["-y", ...args] });

/**
 * Well-known services that work with a pasted key or with none. Addresses were tried on 2026-12-27. `signIn` is
 * set where the service took a sign-in request from an app like this one (tried on 2026-12-30). GitHub takes none, Figma's
 * remote server only from apps it knows.
 */
export const CONNECTION_CATALOG: CatalogConnection[] = [
  { id: "github", name: "GitHub", brand: "github", about: t("Depoları, sorunları ve değişiklik isteklerini okur, yazar."), connection: http("https://api.githubcopilot.com/mcp"),
    key: { url: "https://github.com/settings/personal-access-tokens/new", hint: t("Yalnız botun görmesini istediğin depoları seç.") } },
  { id: "notion", name: "Notion", brand: "notion", about: t("Notion sayfalarında arar, okur ve yazar."), connection: http("https://mcp.notion.com/mcp"), signIn: true,
    key: { connection: npx("@notionhq/notion-mcp-server"), env: "NOTION_TOKEN", url: "https://www.notion.so/profile/integrations", hint: t("Anahtarı aldıktan sonra Notion'da ilgili sayfayı bu bağlantıyla paylaş.") } },
  { id: "linear", name: "Linear", brand: "linear", about: t("İşleri bulur, açar ve günceller."), connection: http("https://mcp.linear.app/mcp"), signIn: true,
    key: { url: "https://linear.app/settings/account/security", hint: t("Linear'da Ayarlar > Security & access altında bir API anahtarı oluştur.") } },
  { id: "figma", name: "Figma", brand: "figma", about: t("Açık tasarımı okur ve koda çevirmeye yardım eder."), connection: http("http://127.0.0.1:3845/mcp"),
    note: t("Figma masaüstü uygulaması açık ve Dev Mode'daki MCP sunucusu etkin olmalı. Figma bunu ücretli planlarda sunuyor.") },
  { id: "playwright", name: "Playwright", brand: "playwright", about: t("Ayrı bir tarayıcıda sayfaları açar, tıklar ve doldurur."), connection: npx("@playwright/mcp") },
  { id: "context7", name: "Context7", brand: "context7", about: t("Yazılım kütüphanelerinin güncel belgelerini getirir."), connection: http("https://mcp.context7.com/mcp") },
  { id: "supabase", name: "Supabase", brand: "supabase", about: t("Supabase projelerini ve veritabanını yönetir."), connection: http("https://mcp.supabase.com/mcp"), signIn: true,
    key: { url: "https://supabase.com/dashboard/account/tokens", hint: t("Bu anahtar bütün projelerine erişir.") } },
  { id: "airtable", name: "Airtable", brand: "airtable", about: t("Tablolardaki kayıtları okur ve düzenler."), connection: http("https://mcp.airtable.com/mcp"), signIn: true,
    key: { url: "https://airtable.com/create/tokens", hint: t("Yalnız botun görmesini istediğin tabloları seç.") } },
  { id: "stripe", name: "Stripe", brand: "stripe", about: t("Müşterileri, ödemeleri ve faturaları okur, yönetir."), connection: http("https://mcp.stripe.com"), signIn: true,
    key: { url: "https://dashboard.stripe.com/apikeys", hint: t("Tam yetkili anahtar yerine kısıtlı bir anahtar kullan.") } },
  { id: "sentry", name: "Sentry", brand: "sentry", about: t("Uygulama hatalarını bulur ve ayrıntısını getirir."), connection: http("https://mcp.sentry.dev/mcp"), signIn: true,
    key: { connection: npx("@sentry/mcp-server"), env: "SENTRY_AUTH_TOKEN", url: "https://sentry.io/settings/account/api/auth-tokens/", hint: t("Okuma izinleri yeter.") } },
  { id: "brave", name: "Brave Search", brand: "brave", about: t("Brave ile internette arar."), connection: npx("@brave/brave-search-mcp-server", "--transport", "stdio"),
    key: { env: "BRAVE_API_KEY", url: "https://api-dashboard.search.brave.com/app/keys", hint: t("Brave'in arama hizmetine üye olman gerekir.") } },
  { id: "exa", name: "Exa", brand: "exa", about: t("İnternette arar ve sayfaların metnini getirir."), connection: http("https://mcp.exa.ai/mcp") },
  { id: "huggingface", name: "Hugging Face", brand: "huggingface", about: t("Yapay zekâ modellerini, veri kümelerini ve makaleleri arar."), connection: http("https://huggingface.co/mcp"),
    key: { optional: true, url: "https://huggingface.co/settings/tokens", hint: t("Anahtarsız da çalışır; kendi hesabını da görsün istersen ekle.") } },
  { id: "chrome-devtools", name: "Chrome DevTools", brand: "chrome", about: t("Bir sayfanın hatalarını ve hızını Chrome'da inceler."), connection: npx("chrome-devtools-mcp", "--no-usage-statistics") },
  { id: "excalidraw", name: "Excalidraw", brand: "excalidraw", about: t("Şema ve çizim hazırlar."), connection: http("https://mcp.excalidraw.com/mcp") },
  { id: "microsoft-learn", name: "Microsoft Learn", brand: "microsoft", about: t("Microsoft'un resmî belgelerinde arar."), connection: http("https://learn.microsoft.com/api/mcp") },
  { id: "cloudflare-docs", name: "Cloudflare Docs", brand: "cloudflare", about: t("Cloudflare belgelerinde arar."), connection: http("https://docs.mcp.cloudflare.com/mcp") },
];

/** The connection to save, with the pasted key in the place this service reads it from. */
export function catalogConnection({ connection, key }: CatalogConnection, value: string): SkillConnection {
  const secret = value.trim();
  if (!key || !secret) return connection;
  const taking = key.connection ?? connection;
  return key.env ? { ...taking, env: { [key.env]: secret } } : { ...taking, bearer_token_env: secret };
}

const address = (url: string) => { try { const { host, pathname } = new URL(url); return host + pathname.replace(/\/+$/, ""); } catch { return url; } };
const packageName = (arg: string) => arg.replace(/(?!^)@[^@/]*$/, "");

/** The saved connection that is this one: the same address, or the same package in any version. */
export function savedConnection<T extends Pick<DashboardSkill, "connection">>({ connection, key }: CatalogConnection, saved: readonly T[]): T | undefined {
  const same = (one: SkillConnection, own: SkillConnection) => one.url ? Boolean(own.url) && address(own.url!) === address(one.url)
    : !own.url && (own.args ?? []).some((arg) => packageName(arg) === one.args![1]);
  return saved.find(({ connection: own }) => Boolean(own) && (same(connection, own!) || Boolean(key?.connection && same(key.connection, own!))));
}
