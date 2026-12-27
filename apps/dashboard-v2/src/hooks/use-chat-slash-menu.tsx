import { useCallback, useEffect, useMemo, useState, type KeyboardEvent } from "react";
import { BrainCircuit, FilePlus2, FolderOpen, Plus, Settings2, WandSparkles, Zap } from "@/components/icons";
import type { ChatProject, DashboardSkill } from "@/lib/api";
import { filterPromptSkills, matchesSlashQuery, MAX_CHAT_SKILLS, slashMenuQuery } from "@/lib/chat-skills";
import {
  agentTarget, brandTarget, reasoningEffortTitle, reasoningEffortsForTarget, supportsFastMode,
  type ChatTarget, type ModelPickerCatalog,
} from "@/components/app/model-picker";
import type { SlashMenuGroup, SlashMenuOption } from "@/components/app/slash-menu";
import { slashMenuOptionId } from "@/components/app/slash-menu";
import { t } from "@amadeus/chat-core/i18n";

type MenuView = "root" | "reasoning" | "projects";

interface Options {
  text: string;
  enabled: boolean;
  readOnly: boolean;
  locked: boolean;
  target: ChatTarget | null;
  catalog: ModelPickerCatalog;
  skills: DashboardSkill[];
  selectedSkillIds: string[];
  chatProjects: ChatProject[];
  chatProjectId?: number | null;
  onTextChange: (text: string) => void;
  onTarget: (target: ChatTarget) => void;
  onSkillSelect: (skill: DashboardSkill) => void;
  onProjectSelect?: (projectId: number | null) => void;
  onNewChat?: () => void;
  onAttach?: () => void;
  onOpenModelPicker: () => void;
  onOpenApprovalPicker?: () => void;
  refreshSkillsIfStale?: () => void;
}

// Other names a command is found by: the permission preset was "Onay modu" before H5.1f.
const COMMAND_KEYWORDS: Record<string, string[]> = { approval: [t("Onay modu")] };

function effortDescription(target: ChatTarget | null): string {
  if (!target?.effort) return t("Varsayılan");
  return reasoningEffortTitle(target.effort);
}

// The target with effort chosen: a brand's keeps its other fields, a native agent's is the agent with it (H3.6d).
function withEffort(target: ChatTarget, effort: string | undefined): ChatTarget {
  return target.kind === "agent" ? agentTarget(target.agent, effort) : brandTarget(target.brand, { ...target, effort });
}

export function useChatSlashMenu({ text, enabled, readOnly, locked, target, catalog, skills,
  selectedSkillIds, chatProjects, chatProjectId, onTextChange, onTarget, onSkillSelect,
  onProjectSelect, onNewChat, onAttach, onOpenModelPicker, onOpenApprovalPicker, refreshSkillsIfStale }: Options) {
  const [view, setView] = useState<MenuView>("root");
  const [activeIndex, setActiveIndex] = useState(0);
  const [dismissedQuery, setDismissedQuery] = useState<string | null>(null);
  const slashQuery = enabled && !readOnly ? slashMenuQuery(text) : null;
  const query = slashQuery !== null && slashQuery !== dismissedQuery ? slashQuery : null;

  const rootGroups = useMemo<SlashMenuGroup[]>(() => {
    const commands: SlashMenuOption[] = [];
    if (!locked) {
      commands.push({ id: "model", label: t("Model"), description: t("Bu sohbetin modelini seç"),
        icon: <Settings2 aria-hidden="true" size={16} />, hasSubmenu: true });
      if (reasoningEffortsForTarget(target, catalog.accounts, catalog.providers).length > 0) {
        commands.push({ id: "reasoning", label: t("Akıl yürütme"), description: effortDescription(target),
          icon: <BrainCircuit aria-hidden="true" size={16} />, hasSubmenu: true });
      }
      if (supportsFastMode(target, catalog.accounts)) {
        commands.push({ id: "fast", label: t("Hızlı"),
          description: t("1,5 kat hız, daha fazla kullanım{part}", { part: target?.kind === "brand" && target.fast ? t(" · Açık") : "" }),
          icon: <Zap aria-hidden="true" size={16} /> });
      }
    }
    if (onOpenApprovalPicker) commands.push({ id: "approval", label: t("İzin hazır ayarı"), description: t("Bu sohbette Plan ya da onay modu seç"),
      icon: <Settings2 aria-hidden="true" size={16} />, hasSubmenu: true });
    if (onProjectSelect && (chatProjects.length > 0 || chatProjectId != null)) {
      commands.push({ id: "project", label: t("Projede çalış"), description: t("Bir projede sohbet başlat"),
        icon: <FolderOpen aria-hidden="true" size={16} />, hasSubmenu: true });
    }
    if (onNewChat) commands.push({ id: "new-chat", label: t("Yeni sohbet"), description: t("Boş bir sohbet aç"),
      icon: <Plus aria-hidden="true" size={16} /> });
    if (onAttach) commands.push({ id: "attach", label: t("Dosya ekle"), description: t("Sohbete dosya ya da görsel ekle"),
      icon: <FilePlus2 aria-hidden="true" size={16} /> });

    const visibleCommands = query === null ? [] : commands.filter((option) =>
      matchesSlashQuery([option.label, option.description ?? "", ...(COMMAND_KEYWORDS[option.id] ?? [])], query));
    const chosen = new Set(selectedSkillIds);
    const visibleSkills = query === null || selectedSkillIds.length >= MAX_CHAT_SKILLS ? []
      : filterPromptSkills(skills, query).filter((skill) => !chosen.has(skill.id)).map((skill) => ({
        id: `skill:${skill.id}`, label: skill.name, description: skill.description,
        icon: <WandSparkles aria-hidden="true" size={16} />, mono: true,
      }));
    return [
      { label: t("Komutlar"), items: visibleCommands },
      { label: t("Skiller"), items: visibleSkills },
    ].filter((group) => group.items.length > 0);
  }, [chatProjectId, chatProjects, catalog.accounts, catalog.providers, locked, onAttach, onNewChat, onProjectSelect, onOpenApprovalPicker,
    query, selectedSkillIds, skills, target]);

  const submenuGroups = useMemo<SlashMenuGroup[]>(() => {
    if (query === null || view === "root") return rootGroups;
    if (view === "reasoning" && target) {
      const levels = [
        { id: "effort:default", label: t("Varsayılan") },
        ...reasoningEffortsForTarget(target, catalog.accounts, catalog.providers).map((effort) => ({
          id: `effort:${effort}`, label: reasoningEffortTitle(effort),
        })),
      ];
      return [{ label: t("Akıl yürütme"), items: levels.map((level) => ({
        ...level, description: target.effort === level.id.slice("effort:".length) ? t("Seçili") : undefined,
        icon: <BrainCircuit aria-hidden="true" size={16} />,
      })) }];
    }
    if (view === "projects") {
      const options: SlashMenuOption[] = chatProjects.map((project) => ({
        id: `project:${project.id}`, label: project.name,
        description: chatProjectId === project.id ? t("Seçili") : undefined,
        icon: <FolderOpen aria-hidden="true" size={16} />,
      }));
      if (chatProjectId != null) options.push({ id: "project:none", label: t("Projeden çıkar"),
        icon: <FolderOpen aria-hidden="true" size={16} /> });
      return [{ label: t("Projede çalış"), items: options }];
    }
    return rootGroups;
  }, [catalog.accounts, catalog.providers, chatProjectId, chatProjects, query, rootGroups, target, view]);

  const flatOptions = submenuGroups.flatMap((group) => group.items);
  const open = query !== null && flatOptions.length > 0;
  const selectedIndex = flatOptions.length ? Math.min(Math.max(activeIndex, 0), flatOptions.length - 1) : -1;

  useEffect(() => { setActiveIndex(0); }, [open, query, view]);
  useEffect(() => {
    if (slashQuery !== null) refreshSkillsIfStale?.();
  }, [refreshSkillsIfStale, slashQuery]);

  const updateText = useCallback((value: string) => {
    setDismissedQuery(null);
    setView("root");
    setActiveIndex(0);
    onTextChange(value);
  }, [onTextChange]);

  const clearQuery = useCallback(() => {
    setDismissedQuery(null);
    setView("root");
    setActiveIndex(0);
    onTextChange("");
  }, [onTextChange]);

  const choose = useCallback((option: SlashMenuOption) => {
    if (view === "root") {
      if (option.id === "reasoning") { setView("reasoning"); setActiveIndex(0); return; }
      if (option.id === "project") { setView("projects"); setActiveIndex(0); return; }
      if (option.id === "approval") { clearQuery(); onOpenApprovalPicker?.(); return; }
      if (option.id === "model") { clearQuery(); onOpenModelPicker(); return; }
      if (option.id === "fast" && target?.kind === "brand") {
        onTarget(brandTarget(target.brand, { ...target, fast: !target.fast }));
        clearQuery(); return;
      }
      if (option.id === "new-chat") { clearQuery(); onNewChat?.(); return; }
      if (option.id === "attach") { clearQuery(); onAttach?.(); return; }
      if (option.id.startsWith("skill:")) {
        const skill = skills.find((candidate) => candidate.id === option.id.slice("skill:".length));
        if (skill) onSkillSelect(skill);
        clearQuery(); return;
      }
    }
    if (view === "reasoning" && target && option.id.startsWith("effort:")) {
      const effort = option.id === "effort:default" ? undefined : option.id.slice("effort:".length);
      onTarget(withEffort(target, effort));
      clearQuery(); return;
    }
    if (view === "projects" && onProjectSelect && option.id.startsWith("project:")) {
      const value = option.id === "project:none" ? null : Number(option.id.slice("project:".length));
      onProjectSelect(value);
      clearQuery();
    }
  }, [clearQuery, onAttach, onNewChat, onOpenModelPicker, onOpenApprovalPicker, onProjectSelect, onSkillSelect, onTarget,
    skills, target, view]);

  const onKeyDown = useCallback((event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (!open) return;
    if (event.key === "Escape") {
      event.preventDefault();
      setDismissedQuery(slashQuery);
      setView("root");
      return;
    }
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault();
      setActiveIndex((index) => {
        const count = flatOptions.length;
        if (!count) return -1;
        return (index + (event.key === "ArrowDown" ? 1 : -1) + count) % count;
      });
      return;
    }
    if (event.key === "ArrowLeft" && view !== "root") {
      event.preventDefault();
      setView("root");
      setActiveIndex(0);
      return;
    }
    if (event.key === "ArrowRight" && flatOptions[selectedIndex]?.hasSubmenu) {
      event.preventDefault();
      choose(flatOptions[selectedIndex]);
      return;
    }
    if (event.key === "Tab" || event.key === "Enter") {
      event.preventDefault();
      if (selectedIndex >= 0) choose(flatOptions[selectedIndex]);
    }
  }, [choose, flatOptions, open, selectedIndex, slashQuery, view]);

  return {
    open,
    groups: submenuGroups,
    activeIndex: selectedIndex,
    activeDescendant: open && selectedIndex >= 0 ? slashMenuOptionId(selectedIndex) : undefined,
    submenuTitle: open && view !== "root" ? view === "reasoning" ? t("Akıl yürütme") : t("Projede çalış") : undefined,
    onActiveChange: setActiveIndex,
    onChoose: choose,
    onKeyDown,
    updateText,
    back: () => { setView("root"); setActiveIndex(0); },
  };
}
