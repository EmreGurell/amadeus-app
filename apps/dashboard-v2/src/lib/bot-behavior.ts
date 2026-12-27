import type { AdminAgent } from "@/hooks/use-agents-admin";
import type { DashboardSkill } from "@/lib/api";
import { formatModelName } from "@/lib/latest-models";
import { t } from "@amadeus/chat-core/i18n";

export interface BotBehavior {
  text: string;
  // A line the user must not skim past.
  warning?: boolean;
}

export const ASK_TEXT = t("Bir şeyi değiştirmeden ya da göndermeden önce sana sorar. Kalıcı izin verdiğin işleri sormadan yapar.");

// What the bot's real settings say, in plain words. Nothing here goes beyond what the settings guarantee.
export function botBehavior(agent: AdminAgent, agents: readonly Pick<AdminAgent, "id" | "name">[]): BotBehavior[] {
  const lines: BotBehavior[] = [];
  const mode = agent.approval_mode || "ask";
  if (mode === "full_auto") {
    lines.push({ warning: true, text: t("Çoğu işi sormadan yapar: dosyaları değiştirir, komut çalıştırır. Bazı uygulama işlemleri için yine de sorar. Yalnız güvendiğin işlerde aç.") });
  } else if (mode === "auto_risky") {
    lines.push({ text: t("Sıradan işleri sormadan yapar, riskli olanları sana sorar.") });
  } else {
    lines.push({ text: ASK_TEXT });
  }
  lines.push({ text: agent.model ? t("Model: {model}.", { model: formatModelName(agent.model) }) : t("Model: varsayılan model.") });
  if (agent.delegation_enabled) {
    const names = agent.delegation_allowed_agents.filter((id) => id !== agent.id)
      .map((id) => agents.find((row) => row.id === id)?.name ?? id);
    lines.push({ text: names.length > 0
      ? t("Gerekirse şu botlara iş verebilir: {names}.", { names: names.join(", ") })
      : t("Gerekirse başka botlara iş verebilir.") });
  } else {
    lines.push({ text: t("Başka botlara iş vermesi açık değil.") });
  }
  if (agent.memory_isolated === true) lines.push({ text: t("Ortak belleği görmez ve ona yazamaz.") });
  if (agent.memory_write_policy === "none") lines.push({ text: t("Belleğe yazmaz, yalnız okur.") });
  return lines;
}

const APP_NOTES: { match: RegExp; text: string; write?: string }[] = [
  { match: /gmail/u, text: t("Maillerini okur, yanıtlar, yeni mail yazar (dosya ekleyebilir) ve çöp kutusuna taşır.") },
  { match: /github/u, text: t("Kod depolarına, sorunlara ve değişiklik isteklerine bakar.") },
  { match: /context[\s-]?7/u, text: t("Kütüphanelerin güncel belgelerine bakar.") },
  { match: /playwright/u, text: t("Web sayfalarını açar, gezer ve dener.") },
  { match: /searxng/u, text: t("İnternette arama yapar.") },
  { match: /obsidian/u, text: t("Notlarını okur."), write: t("Notlarını okur ve yazar.") },
  { match: /figma/u, text: t("Figma tasarımlarına bakar.") },
  { match: /penpot/u, text: t("Penpot tasarımlarına bakar.") },
  { match: /excalidraw/u, text: t("Çizim ve şema hazırlar.") },
];

const APP_NAMES: { match: RegExp; name: string }[] = [
  { match: /playwright/u, name: t("Tarayıcı") },
  { match: /searxng/u, name: t("Web araması") },
  { match: /obsidian/u, name: t("Obsidian notları") },
  { match: /github/u, name: "GitHub" },
];

// The name a non-technical reader knows the app by. One that can write says so, so two rows of one app differ.
export function appName(skill: Pick<DashboardSkill, "id" | "name">): string {
  const identity = `${skill.name} ${skill.id}`.toLocaleLowerCase("en-US");
  const known = APP_NAMES.find((item) => item.match.test(identity));
  if (!known) return skill.name.replace(/\s+MCP$/u, "");
  return /write|yazma/u.test(identity) ? t("{knownName} (yazma izniyle)", { knownName: known.name }) : known.name;
}

export function appNote(skill: Pick<DashboardSkill, "id" | "name" | "description">): string {
  const identity = `${skill.name} ${skill.id}`.toLocaleLowerCase("en-US");
  const known = APP_NOTES.find((note) => note.match.test(identity));
  if (known) return known.write && /write|yazma/u.test(identity) ? known.write : known.text;
  const first = skill.description.trim().split(/\n|(?<=[.!?])\s+/u, 1)[0];
  return first || t("Bağlı uygulama.");
}
