import type { BotTemplateId } from "@/lib/bot-templates";
import { t } from "@amadeus/chat-core/i18n";

export type CustomizeTab = "skills" | "agents" | "connectors" | "store" | "memory";

// What the short "new bot" form hands to the detailed editor. On the short form's own route it is `draft`, so going back restores it.
export interface BotDraft {
  id: string;
  name: string;
  persona: string;
  task: string;
  skillIds: string[];
}

// `env` is the server the bot lives on; absent means this computer. It rides in the route so that coming back to
// a page never opens a server's bot id on this computer.
export type AgentEditorRoute =
  | { mode: "create"; template?: BotTemplateId; detailed?: BotDraft; draft?: BotDraft; env?: string }
  | { mode: "edit"; id: string; from?: "profile"; env?: string }
  | { mode: "profile"; id: string; env?: string };

// How the editor or the short form was left. `id` names the bot that was saved.
export interface AgentLeave {
  saved?: boolean;
  id?: string;
  toList?: boolean;
}

// The places the search window can open. Skills and connections are filters of the store page, not tabs of their own.
// Bots ("agents") have their own entry in the sidebar and draw as their own page.
export const CUSTOMIZE_PLACES: { id: Exclude<CustomizeTab, "agents">; label: string }[] = [
  { id: "skills", label: t("Beceriler") },
  { id: "connectors", label: t("Bağlantılar") },
  { id: "store", label: t("Mağaza") },
  { id: "memory", label: t("Bellek") },
];

export const CUSTOMIZE_TABS: { id: "store" | "memory"; label: string; about: string }[] = [
  { id: "store", label: t("Mağaza"), about: t("Botlarına yeni beceriler öğret, kullandığın uygulamaları bağla.") },
  { id: "memory", label: t("Bellek"), about: t("Botların senden öğrendikleri ve bunların nerede saklandığı.") },
];
