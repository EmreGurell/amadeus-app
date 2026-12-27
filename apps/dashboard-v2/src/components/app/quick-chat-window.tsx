import { PermissionPresetPicker } from "@/components/app/permission-preset-picker";
import type { ApprovalMode } from "@/lib/api";
import { invoke } from "@tauri-apps/api/core";
import { emit, listen, type UnlistenFn } from "@tauri-apps/api/event";
import { getCurrentWindow } from "@tauri-apps/api/window";
import { useEffect, useMemo, useReducer, useRef, useState } from "react";
import { PromptInput, PromptInputBody, PromptInputButton, PromptInputTools, PromptInputTextarea } from "@/components/ai-elements/prompt-input";
import { ArrowUpIcon, VoiceWaveIcon } from "@/components/app/icons";
import { COMPOSER_CLASSES, ComposerEffects, resolvePreferredTarget } from "@/components/app/chat-screen";
import { DictationFooter } from "@/components/app/dictation-footer";
import { agentTarget, ModelPicker, persistStoredTarget, readStoredTarget, storedTarget, useModelPickerCatalog, useSelectedModelCatalog,
  type ChatTarget, type StoredChatTarget } from "@/components/app/model-picker";
import { useDictationComposerGuard } from "@/hooks/use-dictation-composer-guard";
import { useGatewayAgents } from "@/hooks/use-gateway-agents";
import { useVoiceDictationSupported } from "@/hooks/use-voice-dictation-support";
import type { Agent } from "@/lib/api";
import { canShowQuickChatLiveVoice } from "@/lib/quick-chat-flow";
import { t } from "@amadeus/chat-core/i18n";

const QUICK_CHAT_WIDTH = 680;
const QUICK_CHAT_MIN_HEIGHT = 140;
const QUICK_CHAT_MAX_HEIGHT = 640;
const QUICK_CHAT_MAX_MENU_HEIGHT = 420;
const QUICK_CHAT_VERTICAL_PADDING = 12;
const QUICK_CHAT_MENU_SELECTOR = '[data-slot="dropdown-menu-content"][data-state="open"]';
const INITIAL_QUICK_CHAT_GENERATION = 1;

function measureQuickChatHeight(card: HTMLDivElement, menuOpen: boolean): number {
  const cardHeight = card.getBoundingClientRect().height;
  const baseHeight = cardHeight + QUICK_CHAT_VERTICAL_PADDING * 2;
  if (!menuOpen) return Math.ceil(baseHeight);

  const menuTop = Array.from(document.body.querySelectorAll<HTMLElement>(QUICK_CHAT_MENU_SELECTOR))
    .map((menu) => {
      const rect = menu.getBoundingClientRect();
      const menuHeight = Math.min(QUICK_CHAT_MAX_MENU_HEIGHT, Math.max(rect.height, menu.scrollHeight));
      return menu.dataset.side === "top" ? rect.bottom - menuHeight : rect.top;
    })
    .reduce((highest, top) => Math.min(highest, top), Number.POSITIVE_INFINITY);
  if (!Number.isFinite(menuTop)) return Math.ceil(baseHeight);

  return Math.ceil(Math.max(baseHeight, window.innerHeight - menuTop + QUICK_CHAT_VERTICAL_PADDING));
}

type TargetSource = "none" | "default" | "user" | "restore";
type CatalogStatus = "idle" | "loading" | "ready" | "error";

interface QuickChatTargetState {
  generation: number;
  initialized: boolean;
  catalogStatus: CatalogStatus;
  agents: Agent[];
  accounts: ReturnType<typeof useModelPickerCatalog>["accounts"];
  preference: StoredChatTarget | null;
  source: TargetSource;
  target: ChatTarget | null;
  restoreTarget: ChatTarget | null;
}

type QuickChatTargetAction =
  | { type: "initialize"; generation: number; target: ChatTarget | null; agents: Agent[]; accounts: QuickChatTargetState["accounts"] }
  | { type: "shown"; generation: number; preference: StoredChatTarget | null; defaultTarget: ChatTarget | null }
  | { type: "agents-loaded"; generation: number; agents: Agent[]; accounts: ReturnType<typeof useModelPickerCatalog>["accounts"] }
  | { type: "agents-failed"; generation: number }
  | { type: "selected"; target: ChatTarget }
  | { type: "restore"; target: ChatTarget }
  | { type: "hidden"; generation: number };

const initialTargetState: QuickChatTargetState = {
  generation: 0,
  initialized: false,
  catalogStatus: "idle",
  agents: [],
  accounts: [],
  preference: null,
  source: "none",
  target: null,
  restoreTarget: null,
};

function accountCatalogRequired(target: ChatTarget | null): boolean {
  return target?.kind === "brand" && Boolean(target.accountId);
}

function preferenceRequiresAccountCatalog(preference: StoredChatTarget | null): boolean {
  return preference?.kind === "brand"
    && (Boolean(preference.accountId) || (preference.brand === "ollama" && Boolean(preference.model)));
}

function validateAccountTarget(
  target: ChatTarget | null,
  accounts: QuickChatTargetState["accounts"],
): ChatTarget | null {
  if (target?.kind !== "brand" || !target.accountId) return target;
  const account = accounts.find((option) => option.id === target.accountId
    && option.brand === target.brand && option.active
    && (target.brand !== "ollama" || option.model === target.model));
  return account ? target : null;
}

function validatePreferredTarget(
  target: ChatTarget | null,
  preference: StoredChatTarget | null,
  accounts: QuickChatTargetState["accounts"],
): ChatTarget | null {
  if (preference?.kind === "brand" && preference.brand === "ollama" && preference.model
    && !accounts.some((account) => account.brand === "ollama" && account.active && account.model === preference.model)) {
    return null;
  }
  return validateAccountTarget(target, accounts);
}

function validateRestoredTarget(
  target: ChatTarget,
  agents: Agent[],
  accounts: QuickChatTargetState["accounts"],
): ChatTarget | null {
  if (target.kind === "agent") {
    const current = agents.find((agent) => agent.id === target.agent.id && !agent.disabled);
    // The restored agent keeps its chosen effort (H3.6d); the chat screen drops one its model no longer lists.
    return current ? agentTarget(current, target.effort) : null;
  }
  return validateAccountTarget(target, accounts);
}

function quickChatTargetReducer(state: QuickChatTargetState, action: QuickChatTargetAction): QuickChatTargetState {
  switch (action.type) {
    case "initialize":
      if (state.initialized || state.generation !== 0) return state;
      return {
        ...state,
        generation: action.generation,
        initialized: true,
        catalogStatus: "ready",
        agents: action.agents,
        accounts: action.accounts,
        source: action.target ? "default" : "none",
        target: action.target,
      };
    case "shown":
      return {
        generation: action.generation,
        initialized: true,
        catalogStatus: "loading",
        agents: [],
        accounts: [],
        preference: action.preference,
        source: action.defaultTarget ? "default" : "none",
        target: action.defaultTarget,
        restoreTarget: null,
      };
    case "agents-loaded": {
      if (action.generation !== state.generation) return state;
      if (state.source === "restore" && state.restoreTarget) {
        return {
          ...state,
          catalogStatus: "ready",
          agents: action.agents,
          accounts: action.accounts,
          target: validateRestoredTarget(state.restoreTarget, action.agents, action.accounts),
        };
      }
      if (state.source === "user") {
        return {
          ...state,
          catalogStatus: "ready",
          agents: action.agents,
          accounts: action.accounts,
          target: validateAccountTarget(state.target, action.accounts),
        };
      }
      if (state.source === "default" && state.target?.kind === "brand" && !state.target.accountId) {
        return { ...state, catalogStatus: "ready", agents: action.agents, accounts: action.accounts };
      }
      const target = validatePreferredTarget(
        resolvePreferredTarget(state.preference, action.agents, action.accounts),
        state.preference,
        action.accounts,
      );
      return {
        ...state,
        catalogStatus: "ready",
        agents: action.agents,
        accounts: action.accounts,
        source: target ? "default" : "none",
        target,
      };
    }
    case "agents-failed":
      if (action.generation !== state.generation) return state;
      return { ...state, catalogStatus: "error", agents: [], accounts: [], source: "none", target: null, restoreTarget: null };
    case "selected": {
      if (accountCatalogRequired(action.target) && state.catalogStatus !== "ready") return state;
      const target = validateAccountTarget(action.target, state.accounts);
      if (!target) return state;
      return { ...state, source: "user", target, restoreTarget: null };
    }
    case "restore": {
      const target = state.catalogStatus === "ready"
        ? validateRestoredTarget(action.target, state.agents, state.accounts)
        : action.target;
      return {
        ...state,
        source: "restore",
        target: state.catalogStatus === "error"
          || (accountCatalogRequired(action.target) && state.catalogStatus !== "ready") ? null : target,
        restoreTarget: action.target,
      };
    }
    case "hidden":
      return {
        ...state,
        generation: action.generation,
        catalogStatus: "idle",
        agents: [],
        accounts: [],
        source: "none",
        target: null,
        restoreTarget: null,
      };
  }
}

export function QuickChatWindow() {
  const gateway = useGatewayAgents();
  const agents = useMemo(() => gateway.agents.filter((agent) => !agent.disabled), [gateway.agents]);
  const catalog = useModelPickerCatalog();
  const [targetState, dispatchTarget] = useReducer(quickChatTargetReducer, initialTargetState);
  const { target } = targetState;
  const [selectedApprovalMode, setSelectedApprovalMode] = useState<ApprovalMode | null>(null);
  const [text, setText] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [dictationGeneration, setDictationGeneration] = useState(0);
  const [modelMenuOpen, setModelMenuOpen] = useState(false);
  const [modelPickerGeneration, setModelPickerGeneration] = useState(0);
  const cardRef = useRef<HTMLDivElement>(null);
  const lastResizeHeight = useRef<number | null>(null);
  const showGeneration = useRef(INITIAL_QUICK_CHAT_GENERATION);
  const initialVisibilityChecked = useRef(false);
  const shownDuringInitialVisibilityCheck = useRef(false);
  const skipNextShownEvent = useRef(false);
  const accountsRef = useRef(catalog.accounts);
  accountsRef.current = catalog.accounts;
  const dictationGuard = useDictationComposerGuard();
  const dictationSupported = useVoiceDictationSupported();
  const agentsRefreshing = targetState.catalogStatus === "loading";
  const targetSendDisabled = !target || submitting || agentsRefreshing
    || (accountCatalogRequired(target) && targetState.catalogStatus !== "ready")
    || (targetState.catalogStatus === "error" && targetState.source !== "user");
  const pickerAgents = targetState.catalogStatus === "error" ? []
    : targetState.catalogStatus === "ready" ? targetState.agents : agents;
  const pickerAccounts = targetState.catalogStatus === "ready" ? targetState.accounts : catalog.accounts;
  const pickerCatalog = { ...catalog, accounts: pickerAccounts };
  const showLiveVoice = !agentsRefreshing && canShowQuickChatLiveVoice(dictationSupported, target, text);

  useSelectedModelCatalog(target, pickerAccounts, "local", catalog.providers);

  useEffect(() => {
    if (targetState.initialized || targetState.generation !== 0 || gateway.loading || gateway.error || !catalog.accountsLoaded) return;
    const preference = readStoredTarget();
    const target = validatePreferredTarget(
      resolvePreferredTarget(preference, agents, catalog.accounts),
      preference,
      catalog.accounts,
    );
    dispatchTarget({
      type: "initialize",
      generation: INITIAL_QUICK_CHAT_GENERATION,
      target,
      agents,
      accounts: catalog.accounts,
    });
  }, [agents, catalog.accounts, catalog.accountsLoaded, gateway.error, gateway.loading, targetState.generation, targetState.initialized]);

  useEffect(() => {
    let active = true;
    let unlisten: UnlistenFn | undefined;
    initialVisibilityChecked.current = false;
    shownDuringInitialVisibilityCheck.current = false;
    skipNextShownEvent.current = false;
    const handleShown = () => {
      if (!active) return;
      if (!initialVisibilityChecked.current) shownDuringInitialVisibilityCheck.current = true;
      if (skipNextShownEvent.current) {
        skipNextShownEvent.current = false;
        return;
      }
      const generation = ++showGeneration.current;
      setSelectedApprovalMode(null);
      const preference = readStoredTarget();
      const preferredBrand = preference?.kind === "brand"
        ? resolvePreferredTarget(preference, [], accountsRef.current) : null;
      const defaultTarget = preferenceRequiresAccountCatalog(preference)
        ? null : validatePreferredTarget(preferredBrand, preference, accountsRef.current);
      dispatchTarget({ type: "shown", generation, preference, defaultTarget });
      setError(null);
      const accountRefresh = catalog.refreshSnapshot
        ? catalog.refreshSnapshot()
        : catalog.refresh().then(() => ({ accounts: catalog.accounts, current: true }));
      void Promise.all([gateway.refresh(), accountRefresh]).then(([freshAgents, freshCatalog]) => {
        if (!active || generation !== showGeneration.current) return;
        if (!freshAgents || !freshCatalog.current || !freshCatalog.accounts) {
          dispatchTarget({ type: "agents-failed", generation });
          setError(t("Hızlı sohbetin botu yenilenemedi."));
          return;
        }
        dispatchTarget({ type: "agents-loaded", generation, agents: freshAgents, accounts: freshCatalog.accounts });
      }).catch(() => {
        if (!active || generation !== showGeneration.current) return;
        dispatchTarget({ type: "agents-failed", generation });
        setError(t("Hızlı sohbetin botu yenilenemedi."));
      });
    };
    void listen("quick-chat-shown", handleShown).then(async (stop) => {
      unlisten = stop;
      if (!active) {
        stop();
        return;
      }
      const visible = await getCurrentWindow().isVisible();
      if (!active) return;
      if (visible && !shownDuringInitialVisibilityCheck.current) {
        handleShown();
        skipNextShownEvent.current = true;
      }
      initialVisibilityChecked.current = true;
    }).catch(() => {
      if (active) setError(t("Hızlı sohbetin botu yenilenemedi."));
    });
    return () => {
      active = false;
      initialVisibilityChecked.current = false;
      shownDuringInitialVisibilityCheck.current = false;
      skipNextShownEvent.current = false;
      unlisten?.();
    };
  }, [catalog.refresh, catalog.refreshSnapshot, gateway.refresh]);

  useEffect(() => {
    let active = true;
    let unlisten: UnlistenFn | undefined;
    void listen("quick-chat-hidden", () => {
      if (!active) return;
      skipNextShownEvent.current = false;
      showGeneration.current += 1;
      dispatchTarget({ type: "hidden", generation: showGeneration.current });
      setText("");
      setError(null);
      setSubmitting(false);
      setDictationGeneration((generation) => generation + 1);
      setModelMenuOpen(false);
      setModelPickerGeneration((generation) => generation + 1);
    }).then((stop) => {
      unlisten = stop;
      if (!active) stop();
    }).catch(() => {
      if (active) setError(t("Hızlı sohbet penceresinin durumu izlenemedi."));
    });
    return () => {
      active = false;
      unlisten?.();
    };
  }, []);

  useEffect(() => {
    let active = true;
    let unlisten: UnlistenFn | undefined;
    void listen<{ text: string; target: ChatTarget; approvalMode?: ApprovalMode }>("quick-chat-restore", ({ payload }) => {
      if (!active) return;
      dispatchTarget({ type: "restore", target: payload.target });
      setSelectedApprovalMode(payload.approvalMode ?? null);
      setText(payload.text);
      setError(null);
      setSubmitting(false);
    }).then((stop) => {
      unlisten = stop;
      if (!active) stop();
    }).catch(() => {
      if (active) setError(t("Hızlı sohbet taslağı geri yüklenemedi."));
    });
    return () => {
      active = false;
      unlisten?.();
    };
  }, []);

  useEffect(() => {
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented) return;
      event.preventDefault();
      void invoke("quick_chat_hide", { restore: null }).catch(() => {
        setError(t("Hızlı sohbet penceresi gizlenemedi."));
      });
    };
    document.addEventListener("keydown", closeOnEscape);
    return () => document.removeEventListener("keydown", closeOnEscape);
  }, []);

  useEffect(() => {
    const resizeWindow = () => {
      const card = cardRef.current;
      if (!card) return;
      const height = Math.min(QUICK_CHAT_MAX_HEIGHT,
        Math.max(QUICK_CHAT_MIN_HEIGHT, measureQuickChatHeight(card, modelMenuOpen)));
      if (lastResizeHeight.current === height) return;
      lastResizeHeight.current = height;
      void invoke("quick_chat_resize", { height }).catch(() => {
        lastResizeHeight.current = null;
        console.warn("Hızlı sohbet penceresi yeniden boyutlandırılamadı.");
      });
    };
    let resizeFrame: number | null = null;
    const scheduleResize = () => {
      if (resizeFrame !== null) return;
      resizeFrame = requestAnimationFrame(() => {
        resizeFrame = null;
        resizeWindow();
      });
    };
    const card = cardRef.current;
    if (!card) return;
    const observer = new ResizeObserver(scheduleResize);
    observer.observe(card);
    let portalObserver: MutationObserver | undefined;
    if (modelMenuOpen) {
      const syncPortalObservers = () => {
        const menus = new Set(document.body.querySelectorAll(QUICK_CHAT_MENU_SELECTOR));
        observer.disconnect();
        observer.observe(card);
        menus.forEach((menu) => observer.observe(menu));
        if (menus.size > 0) scheduleResize();
      };
      portalObserver = new MutationObserver(syncPortalObservers);
      portalObserver.observe(document.body, { childList: true, subtree: true });
      syncPortalObservers();
    } else {
      scheduleResize();
    }
    return () => {
      if (resizeFrame !== null) cancelAnimationFrame(resizeFrame);
      portalObserver?.disconnect();
      observer.disconnect();
    };
  }, [modelMenuOpen]);

  useEffect(() => {
    const focusComposer = () => document.querySelector<HTMLTextAreaElement>("textarea[name=message]")?.focus();
    window.addEventListener("focus", focusComposer);
    focusComposer();
    return () => window.removeEventListener("focus", focusComposer);
  }, []);

  const approvalMode = selectedApprovalMode ?? (target?.kind === "agent" ? target.agent.approval_mode || "ask" : "ask");

  const selectTarget = (selection: ChatTarget) => {
    dispatchTarget({ type: "selected", target: selection });
    setError(null);
    persistStoredTarget(storedTarget(selection));
  };

  const send = async (submittedText: string, liveVoice = false) => {
    if (targetSendDisabled || (!liveVoice && !submittedText.trim())) return;
    if (liveVoice && (dictationGuard.blocked || !showLiveVoice)) return;
    setError(null);
    setSubmitting(true);
    try {
      await invoke("quick_chat_submit", {
        submission: { text: submittedText, target, approvalMode, ...(liveVoice ? { liveVoice: true } : {}) },
      });
      setSubmitting(false);
    } catch {
      setError(t("Mesaj ana pencereye iletilemedi. Yeniden dene."));
      setSubmitting(false);
    }
  };

  return (
    <main className="dark flex h-screen w-screen items-end justify-end bg-transparent px-5 py-3 text-foreground">
      <div ref={cardRef} className="w-full" style={{ maxWidth: QUICK_CHAT_WIDTH }}>
        <ComposerEffects turnActive={false}>
          <PromptInput
            className={`${COMPOSER_CLASSES.promptInput} w-full`}
            disableFileDrop
            onPasteCapture={(event) => {
              if (Array.from(event.clipboardData.items).some((item) => item.kind === "file")) {
                event.preventDefault();
                event.stopPropagation();
              }
            }}
            onSubmit={({ text: submitted }) => {
              if (!dictationGuard.canSubmit() || !submitted.trim()) return;
              void send(submitted);
            }}
          >
            <PromptInputBody>
              <PromptInputTextarea
                aria-label={t("Mesaj")}
                autoFocus
                className={COMPOSER_CLASSES.textarea}
                onChange={(event) => setText(event.currentTarget.value)}
                onKeyDown={(event) => {
                  if (event.key !== "Escape" && dictationGuard.preventEnter(event)) return;
                  if (targetSendDisabled && event.key === "Enter" && !event.shiftKey) event.preventDefault();
                }}
                placeholder={t("İstediğini yaptır")}
                readOnly={dictationGuard.blocked}
                value={text}
              />
            </PromptInputBody>
            <DictationFooter
              disabled={targetSendDisabled}
              footerClassName={COMPOSER_CLASSES.footer}
              onDictationStateChange={dictationGuard.update}
              onSend={(dictated) => { void send(dictated); }}
              scopeKey={`quick-chat:${dictationGeneration}`}
              sendDisabled={targetSendDisabled}
              text={text}
              onTextChange={setText}
            >
              {(microphone) => <>
                <PromptInputTools>
                  {/* A quick chat has no plan mode: the picker offers the three modes only. */}
                  <PermissionPresetPicker value={approvalMode}
                    onChange={(preset) => { if (preset !== "plan") setSelectedApprovalMode(preset); }} />
                </PromptInputTools>
                <PromptInputTools>
                  <ModelPicker
                    key={modelPickerGeneration}
                    agents={pickerAgents}
                    catalog={pickerCatalog}
                    disabled={agentsRefreshing || submitting}
                    onChange={selectTarget}
                    onOpenSettings={() => { void emit("quick-chat-open-settings"); }}
                    onOpenStateChange={setModelMenuOpen}
                    value={target}
                  />
                  {microphone}
                  {text.trim() && <PromptInputButton
                    aria-label={t("Gönder")}
                    className={COMPOSER_CLASSES.button}
                    disabled={targetSendDisabled}
                    type="submit"
                  ><ArrowUpIcon /></PromptInputButton>}
                  {showLiveVoice && <PromptInputButton
                    aria-label={t("Canlı sesli sohbeti başlat")}
                    className={COMPOSER_CLASSES.button}
                    disabled={dictationGuard.blocked || targetSendDisabled}
                    onClick={() => { void send("", true); }}
                    type="button"
                  ><VoiceWaveIcon /></PromptInputButton>}
                </PromptInputTools>
              </>}
            </DictationFooter>
          </PromptInput>
        </ComposerEffects>
        {error && <p role="alert" className="mt-2 text-xs text-error">{error}</p>}
      </div>
    </main>
  );
}
