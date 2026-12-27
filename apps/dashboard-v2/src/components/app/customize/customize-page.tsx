import { useEffect, useState } from "react";
import { Search } from "@/components/icons";
import { AgentsTab } from "@/components/app/customize/agents-tab";
import { MemoryTab } from "@/components/app/customize/memory-tab";
import { AgentEditorPage } from "@/components/app/customize/agent-editor-page";
import { BotCreateForm } from "@/components/app/customize/bot-create-form";
import { BotProfilePage } from "@/components/app/customize/bot-profile-page";
import { StorePage, storeStart } from "@/components/app/customize/store-page";
import { CUSTOMIZE_TABS, type AgentEditorRoute, type AgentLeave, type CustomizeTab } from "@/components/app/customize/types";
import { Input } from "@/components/ui/input";
import { t } from "@amadeus/chat-core/i18n";

interface CustomizePageProps {
  sidebarCollapsed?: boolean;
  tab: CustomizeTab;
  onTabChange: (tab: CustomizeTab) => void;
  editor?: AgentEditorRoute;
  onAgentRoute: (editor: AgentEditorRoute) => void;
  onAgentLeave: (leave?: AgentLeave) => void;
  onTalk: (agentId: string, text?: string) => void;
  onAgentDirtyChange: (dirty: boolean) => void;
}

export function CustomizePage({ tab, onTabChange, editor, onAgentRoute, onAgentLeave, onAgentDirtyChange, onTalk, sidebarCollapsed = false }: CustomizePageProps) {
  const [query, setQuery] = useState("");
  // Kept here, so a look at Bellek and back finds the store as it was left.
  const [filter, setFilter] = useState(() => storeStart(tab));
  // "Beceriler" and "Bağlantılar" stay addresses of their own (the search window): each opens its own filter.
  useEffect(() => { if (tab === "skills" || tab === "connectors") setFilter(storeStart(tab)); }, [tab]);
  const bots = tab === "agents";
  const shown = tab === "memory" ? "memory" : "store";

  if (tab === "agents" && editor?.mode === "profile") {
    return <BotProfilePage id={editor.id} onList={() => onAgentLeave({ toList: true })} onSettings={(id) => onAgentRoute({ mode: "edit", id, from: "profile" })} onTalk={onTalk} sidebarCollapsed={sidebarCollapsed} />;
  }
  if (tab === "agents" && editor?.mode === "create" && !editor.detailed) {
    return <BotCreateForm onDirtyChange={onAgentDirtyChange} onLeave={onAgentLeave} draft={editor.draft} onOpenAgent={onAgentRoute} sidebarCollapsed={sidebarCollapsed} templateId={editor.template} />;
  }
  if (tab === "agents" && editor) {
    return <AgentEditorPage sidebarCollapsed={sidebarCollapsed} editor={editor} onDirtyChange={onAgentDirtyChange} onNavigateToList={onAgentLeave} />;
  }

  return (
    <main className="min-h-0 flex-1 overflow-y-auto">
      <div className="mx-auto w-full max-w-[1040px] px-10 pt-6 pb-10">
        <div className="flex items-center justify-between gap-6">
        <h1 className="text-[20px] font-semibold leading-7 text-foreground">{bots ? t("Botlar") : t("Özelleştir")}</h1>
        <label className="sr-only" htmlFor="customize-search">{bots ? t("Botlarda ara") : t("Özelleştir içinde ara")}</label>
        <div className="relative w-64 min-w-0">
          <Search aria-hidden="true" className="absolute top-1/2 left-3 size-4 -translate-y-1/2 text-text-dim" />
          <Input
            autoComplete="off"
            className="h-8 rounded-lg border-[var(--customize-divider)] bg-[var(--customize-input)] pr-3 pl-9 text-[13px] text-foreground placeholder:text-text-dim focus-visible:ring-0"
            id="customize-search"
            onChange={(event) => setQuery(event.currentTarget.value)}
            placeholder={bots ? t("Bot ara…") : shown === "memory" ? t("Bellekte ara…") : t("Mağazada ara…")}
            value={query}
          />
        </div>
        </div>

        {!bots && <div aria-label={t("Özelleştir sekmeleri")} className="mt-4 flex flex-wrap gap-2" role="tablist">
          {CUSTOMIZE_TABS.map((item) => (
            <button
              aria-selected={shown === item.id}
              className={`h-8 rounded-lg px-4 text-[13px] transition-colors ${shown === item.id
                ? "bg-[var(--settings-selected)] font-semibold text-foreground"
                : "font-normal text-muted-foreground hover:text-foreground"}`}
              key={item.id}
              onClick={() => { if (shown !== item.id) onTabChange(item.id); }}
              role="tab"
              type="button"
            >
              {item.label}
            </button>
          ))}
        </div>}

        {!bots && <p className="mt-3 text-[13px] leading-5 text-muted-foreground">{CUSTOMIZE_TABS.find((item) => item.id === shown)?.about}</p>}

        <div className="mt-6">
          {tab === "agents" && <AgentsTab onOpenAgent={onAgentRoute} onTalk={onTalk} query={query} />}
          {!bots && shown === "store" && <StorePage filter={filter} onFilter={setFilter} onTabChange={onTabChange} query={query} tab={tab} />}
          {tab === "memory" && <MemoryTab query={query} />}
        </div>
      </div>
    </main>
  );
}
