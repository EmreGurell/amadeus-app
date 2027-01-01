import { useEffect, useState } from "react";
import { Search } from "@/components/icons";
import { AgentsTab } from "@/components/app/customize/agents-tab";
import { MemoryTab } from "@/components/app/customize/memory-tab";
import { AgentEditorPage } from "@/components/app/customize/agent-editor-page";
import { BotCreateForm } from "@/components/app/customize/bot-create-form";
import { BotProfilePage } from "@/components/app/customize/bot-profile-page";
import { StorePage, storeStart } from "@/components/app/customize/store-page";
import { CUSTOMIZE_TABS, type AgentEditorRoute, type AgentLeave, type CustomizeTab } from "@/components/app/customize/types";
import { BotEnvironmentProvider } from "@/components/app/customize/bot-environment-provider";
import { EnvironmentSelect } from "@/components/app/environment-select";
import { Input } from "@/components/ui/input";
import { LOCAL_ENV } from "@/lib/connection-client";
import { t } from "@amadeus/chat-core/i18n";

interface CustomizePageProps {
  sidebarCollapsed?: boolean;
  tab: CustomizeTab;
  onTabChange: (tab: CustomizeTab) => void;
  editor?: AgentEditorRoute;
  onAgentRoute: (editor: AgentEditorRoute) => void;
  onAgentLeave: (leave?: AgentLeave) => void;
  // `env`: the server whose bot it is; absent for this computer.
  onTalk: (agentId: string, text?: string, env?: string) => void;
  onAgentDirtyChange: (dirty: boolean) => void;
}

export function CustomizePage({ tab, onTabChange, editor, onAgentRoute, onAgentLeave, onAgentDirtyChange, onTalk, sidebarCollapsed = false }: CustomizePageProps) {
  const [query, setQuery] = useState("");
  // The environment of the bot list. Opening a bot carries it in the route, so profile, editor and form keep it, and
  // coming back to the list shows the same one.
  const [listEnv, setListEnv] = useState(editor?.env ?? LOCAL_ENV);
  const env = editor ? editor.env ?? LOCAL_ENV : listEnv;
  const openAgent = (next: AgentEditorRoute) => onAgentRoute(env === LOCAL_ENV ? next : { ...next, env });
  const leaveAgent = (leave?: AgentLeave) => { setListEnv(env); onAgentLeave(leave); };
  const talk = (...args: [agentId: string, text?: string]) => env === LOCAL_ENV ? onTalk(...args) : onTalk(args[0], args[1], env);
  // Kept here, so a look at Bellek and back finds the store as it was left.
  const [filter, setFilter] = useState(() => storeStart(tab));
  // "Beceriler" and "Bağlantılar" stay addresses of their own (the search window): each opens its own filter.
  useEffect(() => { if (tab === "skills" || tab === "connectors") setFilter(storeStart(tab)); }, [tab]);
  const bots = tab === "agents";
  const shown = tab === "memory" ? "memory" : "store";

  if (tab === "agents" && editor?.mode === "profile") {
    return <BotEnvironmentProvider env={env} key={env}><BotProfilePage id={editor.id} onList={() => leaveAgent({ toList: true })} onSettings={(id) => openAgent({ mode: "edit", id, from: "profile" })} onTalk={talk} sidebarCollapsed={sidebarCollapsed} /></BotEnvironmentProvider>;
  }
  if (tab === "agents" && editor?.mode === "create" && !editor.detailed) {
    return <BotEnvironmentProvider env={env} key={env}><BotCreateForm onDirtyChange={onAgentDirtyChange} onLeave={leaveAgent} draft={editor.draft} onOpenAgent={openAgent} sidebarCollapsed={sidebarCollapsed} templateId={editor.template} /></BotEnvironmentProvider>;
  }
  if (tab === "agents" && editor) {
    return <BotEnvironmentProvider env={env} key={env}><AgentEditorPage sidebarCollapsed={sidebarCollapsed} editor={editor} onDirtyChange={onAgentDirtyChange} onNavigateToList={leaveAgent} /></BotEnvironmentProvider>;
  }

  return (
    <main className="min-h-0 flex-1 overflow-y-auto">
      <div className="mx-auto w-full max-w-[1040px] px-10 pt-6 pb-10">
        <div className="flex items-center justify-between gap-6">
        <h1 className="text-[20px] font-semibold leading-7 text-foreground">{bots ? t("Botlar") : t("Özelleştir")}</h1>
        <label className="sr-only" htmlFor="customize-search">{bots ? t("Botlarda ara") : t("Özelleştir içinde ara")}</label>
        <div className="flex min-w-0 items-center gap-3">
        {bots && <EnvironmentSelect env={listEnv} label={t("Bot ortamı")} onChange={setListEnv} />}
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
          {tab === "agents" && <BotEnvironmentProvider env={env} key={env}><AgentsTab key={env} onOpenAgent={openAgent} onTalk={talk} query={query} /></BotEnvironmentProvider>}
          {!bots && shown === "store" && <StorePage filter={filter} onFilter={setFilter} onTabChange={onTabChange} query={query} tab={tab} />}
          {tab === "memory" && <MemoryTab query={query} />}
        </div>
      </div>
    </main>
  );
}
