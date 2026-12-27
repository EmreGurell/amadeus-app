import { t } from "@amadeus/chat-core/i18n";
export interface BotRole {
  role: string;
  summary: string;
}

const CUSTOM_ROLE = t("Özel bot");
const NO_DESCRIPTION = t("Açıklama yok");

const BUILT_IN_ROLES: Record<string, BotRole> = {
  amadeus: { role: t("Orkestra şefi"), summary: t("İsteğini dinler, doğru botu işe koşar, sonucu toparlar.") },
  architect: { role: t("Yazılım mimarı"), summary: t("Projenin yapısını planlar, kod yazılmadan önce nasıl kurulacağına karar verir.") },
  coder: { role: t("Yazılımcı"), summary: t("İstediğin özelliği yazar, hataları bulup düzeltir.") },
  reviewer: { role: t("Kod denetçisi"), summary: t("Yazılmış kodu okur, hataları ve riskleri işaretler.") },
  qa: { role: t("Test uzmanı"), summary: t("Uygulamayı dener, çalışmayan yerleri bulup raporlar.") },
  devops: { role: t("Sistem ve yayın uzmanı"), summary: t("Sunucuları, kurulumları ve yayına alma işlerini yürütür.") },
  designer: { role: t("Tasarımcı"), summary: t("Ekranların görünüşünü ve kullanım akışını düzenler.") },
  product: { role: t("Ürün yöneticisi"), summary: t("Neyin önce yapılacağına karar verir, işi net görevlere böler.") },
  researcher: { role: t("Araştırmacı"), summary: t("Bir konuyu kaynaklarda arar, bulduklarını özetler.") },
  librarian: { role: t("Kütüphaneci"), summary: t("Notları ve belgeleri düzenler, aradığın bilgiyi bulur.") },
  marketer: { role: t("Pazarlamacı"), summary: t("Ürünü kime ve nasıl anlatacağını planlar.") },
  copywriter: { role: t("Metin yazarı"), summary: t("Başlık, duyuru ve tanıtım yazılarını kaleme alır.") },
  "chief-of-staff": { role: t("Özel kalem"), summary: t("Günlük işlerini, takvimini ve önceliklerini toparlar.") },
  companion: { role: t("Sohbet arkadaşı"), summary: t("Seninle rahatça konuşur, düşündüklerini dinler.") },
  influencer: { role: t("Sosyal medya uzmanı"), summary: t("Paylaşım fikirleri üretir, gönderileri hazırlar.") },
  "satis-elemani": { role: t("Satış elemanı"), summary: t("Müşteri yazışmalarını okur, teklif ve yanıt taslakları hazırlar.") },
  yazilimci: { role: t("Yazılımcı"), summary: t("Kodu okur, istediğin değişikliği yazar ve dener.") },
  "ik-uzmani": { role: t("İK uzmanı"), summary: t("Aday yazışmalarını, ilan metinlerini ve mülakat sorularını hazırlar.") },
  "kisisel-asistan": { role: t("Kişisel asistan"), summary: t("Postanı ve notlarını okur, günün için seni hazırlar.") },
};

export function firstSentence(text: string): string {
  const trimmed = text.trim();
  if (!trimmed) return NO_DESCRIPTION;
  return trimmed.split(/\n|(?<=[.!?])\s+/u, 1)[0];
}

// A bot made from a template and saved with a taken id ends in -2, -3 ...
export function botRoleFor(agent: { id: string; persona: string }): BotRole {
  const id = agent.id.toLocaleLowerCase("en-US");
  const known = BUILT_IN_ROLES[id] ?? BUILT_IN_ROLES[id.replace(/-\d+$/u, "")];
  return known ?? { role: CUSTOM_ROLE, summary: firstSentence(agent.persona) };
}

export type BotGroup = "mine" | "daily" | "software";

const SOFTWARE_IDS = ["amadeus", "architect", "coder", "reviewer", "qa", "devops", "designer", "product"];
const DAILY_IDS = ["researcher", "librarian", "marketer", "copywriter", "chief-of-staff", "companion", "influencer"];

export function isBuiltInBotId(id: string): boolean {
  const key = id.toLocaleLowerCase("en-US");
  return SOFTWARE_IDS.includes(key) || DAILY_IDS.includes(key);
}

// Built-in bots keep their fixed order; a bot made from a template or by hand is the user's own.
export function botGroupFor(agent: { id: string }): BotGroup {
  const key = agent.id.toLocaleLowerCase("en-US");
  return SOFTWARE_IDS.includes(key) ? "software" : DAILY_IDS.includes(key) ? "daily" : "mine";
}

export function botGroupOrder(agent: { id: string }): number {
  const key = agent.id.toLocaleLowerCase("en-US");
  const software = SOFTWARE_IDS.indexOf(key);
  return software >= 0 ? software : DAILY_IDS.indexOf(key);
}

// Folds İ, ı and i (and the other Turkish letters) so "ARCHİTECT" and "architect" read the same.
export function foldBotText(text: string): string {
  return text.replace(/İ/gu, "i").replace(/ı/gu, "i").toLocaleLowerCase("en-US")
    .normalize("NFKD").replace(/\p{Diacritic}/gu, "").replace(/\s+/gu, " ").trim();
}

export interface BotTitle {
  title: string;
  // A muted line under the title, or null when it would only repeat it.
  subtitle: string | null;
}

export function botTitleFor(agent: { id: string; name: string; persona: string }): BotTitle {
  const { role } = botRoleFor(agent);
  const name = agent.name.trim();
  if (isBuiltInBotId(agent.id)) {
    const repeats = name === "" || [role, agent.id.toLocaleUpperCase("en-US")].some((same) => foldBotText(same) === foldBotText(name));
    return { title: role, subtitle: repeats ? null : name };
  }
  const title = name || agent.id;
  return { title, subtitle: foldBotText(role) === foldBotText(title) ? null : role };
}
