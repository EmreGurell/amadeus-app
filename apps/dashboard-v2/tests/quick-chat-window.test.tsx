// @vitest-environment jsdom
import { act, useState, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { QuickChatWindow } from "@/components/app/quick-chat-window";

const mocks = vi.hoisted(() => {
  const state = {
    storedTarget: null as unknown,
    gatewayAgents: [] as Array<{ id: string; name: string; brand: string; engine: string | null; disabled: boolean }>,
    accounts: [] as Array<{ id: string; brand: string; model: string | null; active: boolean }>,
  };
  return {
    state,
    invoke: vi.fn(),
    listen: vi.fn(),
    windowIsVisible: vi.fn(async () => false),
    listeners: new Map<string, (event: { payload: unknown }) => void>(),
    dictationSupported: true as boolean | null,
    preferredTarget: { kind: "brand", brand: "codex", model: "selected-model" } as unknown,
    dictationBlocked: false,
    readStoredTarget: vi.fn(() => state.storedTarget),
    refreshAgents: vi.fn(async () => state.gatewayAgents),
    refreshCatalog: vi.fn(async () => ({ accounts: state.accounts, current: true })),
    refreshCatalogVoid: vi.fn(async () => {}),
  };
});

let nextAnimationFrameId = 0;
let animationFrameCallbacks = new Map<number, FrameRequestCallback>();
let resizeObserverCallbacks: Array<() => void> = [];

function flushAnimationFrames() {
  const callbacks = Array.from(animationFrameCallbacks.values());
  animationFrameCallbacks.clear();
  callbacks.forEach((callback) => callback(0));
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((resolvePromise) => { resolve = resolvePromise; });
  return { promise, resolve };
}

vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));
vi.mock("@tauri-apps/api/event", () => ({
  emit: vi.fn(),
  listen: mocks.listen,
}));
vi.mock("@tauri-apps/api/window", () => ({
  getCurrentWindow: () => ({ isVisible: mocks.windowIsVisible }),
}));
vi.mock("@/components/app/chat-screen", () => ({
  COMPOSER_CLASSES: {
    promptInput: "composer-card",
    textarea: "composer-textarea",
    footer: "composer-footer",
    button: "composer-send",
  },
  ComposerEffects: ({ children }: { children: ReactNode }) => <>{children}</>,
  resolvePreferredTarget: (preference: unknown, agents: typeof mocks.state.gatewayAgents = []) => {
    const stored = preference as { kind?: string; agentId?: string } | null;
    if (stored?.kind === "agent") {
      const saved = agents.find((agent) => agent.id === stored.agentId && !agent.disabled);
      const fallback = saved ?? agents.find((agent) => !agent.disabled);
      return fallback ? { kind: "agent", agent: fallback } : null;
    }
    return preference ?? mocks.preferredTarget;
  },
}));
vi.mock("@/components/app/dictation-footer", () => ({
  DictationFooter: ({ children }: { children: (microphone: ReactNode) => ReactNode }) => <div>{children(<button aria-label="Mikrofon" type="button" />)}</div>,
}));
vi.mock("@/components/app/model-picker", () => ({
  ModelPicker: ({ value, onChange, onOpenStateChange, catalog }: {
    value: { kind?: string; brand?: string; accountId?: string; agent?: { id: string } } | null;
    onChange: (target: { kind: "brand"; brand: string }) => void;
    onOpenStateChange?: (open: boolean) => void;
    catalog: { accounts: typeof mocks.state.accounts };
  }) => {
    const [open, setOpen] = useState(false);
    return <>
      <button aria-label="Model seçici" aria-expanded={open} onClick={() => {
        const nextOpen = !open;
        setOpen(nextOpen);
        onOpenStateChange?.(nextOpen);
      }} data-account-id={value?.kind === "brand" ? value.accountId : undefined}
        data-account-count={catalog.accounts.length} type="button">{value?.kind === "agent" ? value.agent?.id : value?.brand ?? "Hedef"}</button>
      <button aria-label="C hedefini seç" onClick={() => onChange({ kind: "brand", brand: "openai" })} type="button">C seç</button>
    </>;
  },
  persistStoredTarget: vi.fn((target: unknown) => { mocks.state.storedTarget = target; }),
  readStoredTarget: mocks.readStoredTarget,
  storedTarget: vi.fn((target) => target),
  useModelPickerCatalog: () => ({
    providers: [], accounts: mocks.state.accounts, loaded: true, accountsLoaded: true,
    refresh: mocks.refreshCatalogVoid, refreshSnapshot: mocks.refreshCatalog,
  }),
  useSelectedModelCatalog: vi.fn(),
}));
vi.mock("@/components/ai-elements/prompt-input", () => ({
  PromptInput: ({ children, className, onSubmit, ...props }: {
    children: ReactNode;
    className?: string;
    onSubmit: (payload: { text: string }) => void;
  }) => <form className={className} onSubmit={(event) => {
    event.preventDefault();
    onSubmit({ text: (event.currentTarget.querySelector("textarea") as HTMLTextAreaElement).value });
  }} {...props}>{children}</form>,
  PromptInputBody: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  PromptInputButton: ({ children, ...props }: React.ComponentProps<"button">) => <button {...props}>{children}</button>,
  PromptInputTools: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  PromptInputTextarea: (props: React.ComponentProps<"textarea">) => <textarea {...props} />,
}));
vi.mock("@/components/app/icons", () => ({
  ArrowUpIcon: () => <span aria-hidden="true">send</span>,
  ApproveShieldIcon: () => <span aria-hidden="true">approve</span>,
  VoiceWaveIcon: () => <span aria-hidden="true">voice</span>,
}));
vi.mock("@/hooks/use-dictation-composer-guard", () => ({
  useDictationComposerGuard: () => ({ blocked: mocks.dictationBlocked, canSubmit: () => true, preventEnter: () => false, update: vi.fn() }),
}));
vi.mock("@/hooks/use-voice-dictation-support", () => ({
  useVoiceDictationSupported: () => mocks.dictationSupported,
}));
vi.mock("@/hooks/use-gateway-agents", () => ({ useGatewayAgents: () => ({
  agents: mocks.state.gatewayAgents,
  loading: false,
  error: null,
  retry: vi.fn(),
  refresh: mocks.refreshAgents,
}) }));

describe("Quick Chat window", () => {
  let root: Root | undefined;
  let container: HTMLDivElement;

  beforeEach(() => {
    nextAnimationFrameId = 0;
    animationFrameCallbacks = new Map();
    resizeObserverCallbacks = [];
    vi.stubGlobal("requestAnimationFrame", (callback: FrameRequestCallback) => {
      const id = ++nextAnimationFrameId;
      animationFrameCallbacks.set(id, callback);
      return id;
    });
    vi.stubGlobal("cancelAnimationFrame", (id: number) => animationFrameCallbacks.delete(id));
    mocks.invoke.mockReset();
    mocks.listen.mockReset();
    mocks.windowIsVisible.mockReset().mockResolvedValue(false);
    mocks.listeners.clear();
    mocks.dictationSupported = true;
    mocks.preferredTarget = { kind: "brand", brand: "codex", model: "selected-model" };
    mocks.dictationBlocked = false;
    mocks.state.storedTarget = { kind: "brand", brand: "codex", model: "selected-model" };
    mocks.state.gatewayAgents = [];
    mocks.state.accounts = [];
    mocks.readStoredTarget.mockClear();
    mocks.refreshAgents.mockReset();
    mocks.refreshAgents.mockImplementation(async () => mocks.state.gatewayAgents);
    mocks.refreshCatalog.mockReset();
    mocks.refreshCatalog.mockImplementation(async () => ({ accounts: mocks.state.accounts, current: true }));
    mocks.listen.mockImplementation(async (event: string, handler: (event: { payload: unknown }) => void) => {
      mocks.listeners.set(event, handler);
      return () => mocks.listeners.delete(event);
    });
    mocks.invoke.mockResolvedValue(undefined);
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    vi.stubGlobal("ResizeObserver", class {
      constructor(callback: ResizeObserverCallback) {
        resizeObserverCallbacks.push(() => callback([], this as unknown as ResizeObserver));
      }
      observe() {}
      disconnect() {}
    });
  });

  afterEach(async () => {
    if (root) await act(async () => root?.unmount());
    root = undefined;
    document.body.innerHTML = "";
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("shows the composer and model, dictation, and send controls without an add button", async () => {
    await act(async () => root?.render(<QuickChatWindow />));

    expect(container.querySelector(".composer-card")).not.toBeNull();
    expect(container.querySelector('button[aria-label="Model seçici"]')).not.toBeNull();
    expect(container.querySelector('button[aria-label="Mikrofon"]')).not.toBeNull();
    expect(container.querySelector('button[aria-label="Canlı sesli sohbeti başlat"]')).not.toBeNull();
    expect(container.querySelector('button[aria-label="Ekle"]')).toBeNull();
    expect(container.querySelector('textarea[aria-label="Mesaj"]')).not.toBeNull();
  });

  it("marks the successful mount catalog generation ready for a pinned account target", async () => {
    const account = { id: "ollama-account", brand: "ollama", model: "qwen3:8b", active: true };
    mocks.state.accounts = [account];
    mocks.state.storedTarget = {
      kind: "brand", brand: "ollama", accountId: account.id, model: account.model,
    };

    await act(async () => root?.render(<QuickChatWindow />));

    const picker = container.querySelector('button[aria-label="Model seçici"]') as HTMLButtonElement;
    expect(picker.dataset.accountId).toBe(account.id);
    const textarea = container.querySelector("textarea") as HTMLTextAreaElement;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
      setter?.call(textarea, "Send from the initial catalog");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      (container.querySelector("form") as HTMLFormElement).dispatchEvent(
        new Event("submit", { bubbles: true, cancelable: true }),
      );
      await Promise.resolve();
    });

    expect(mocks.refreshAgents).not.toHaveBeenCalled();
    expect(mocks.refreshCatalog).not.toHaveBeenCalled();
    expect(mocks.invoke).toHaveBeenCalledWith("quick_chat_submit", {
      submission: {
        approvalMode: "ask",
        text: "Send from the initial catalog",
        target: { kind: "brand", brand: "ollama", accountId: account.id, model: account.model },
      },
    });
  });

  it("recovers a missed first show from native visibility and sends an account target after refresh", async () => {
    const account = { id: "ollama-account", brand: "ollama", model: "qwen3:8b", active: true };
    const refresh = deferred<{ accounts: typeof mocks.state.accounts | null; current: boolean }>();
    mocks.state.accounts = [account];
    mocks.state.storedTarget = {
      kind: "brand", brand: "ollama", accountId: account.id, model: account.model,
    };
    mocks.refreshCatalog.mockReturnValueOnce(refresh.promise);
    mocks.windowIsVisible.mockResolvedValue(true);

    await act(async () => {
      root?.render(<QuickChatWindow />);
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(mocks.listeners.get("quick-chat-shown")).toBeDefined();
    expect(mocks.refreshAgents).toHaveBeenCalledOnce();
    expect(mocks.refreshCatalog).toHaveBeenCalledOnce();
    expect(container.querySelector('button[aria-label="Model seçici"]')?.textContent).toBe("Hedef");

    await act(async () => {
      refresh.resolve({ accounts: [account], current: true });
      await refresh.promise;
      await Promise.resolve();
    });

    const picker = container.querySelector('button[aria-label="Model seçici"]') as HTMLButtonElement;
    expect(picker.textContent).toBe("ollama");
    expect(picker.dataset.accountId).toBe(account.id);

    const textarea = container.querySelector("textarea") as HTMLTextAreaElement;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
      setter?.call(textarea, "Send through Ollama");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      (container.querySelector("form") as HTMLFormElement).dispatchEvent(
        new Event("submit", { bubbles: true, cancelable: true }),
      );
      await Promise.resolve();
    });

    expect(mocks.invoke).toHaveBeenCalledWith("quick_chat_submit", {
      submission: {
        approvalMode: "ask",
        text: "Send through Ollama",
        target: { kind: "brand", brand: "ollama", accountId: account.id, model: account.model },
      },
    });
  });

  it("refreshes the default target on each show and keeps restore targets in priority", async () => {
    await act(async () => root?.render(<QuickChatWindow />));
    expect(container.querySelector('button[aria-label="Model seçici"]')?.textContent).toBe("codex");

    await act(async () => mocks.listeners.get("quick-chat-hidden")?.({ payload: null }));
    mocks.state.storedTarget = { kind: "brand", brand: "claude", model: "target-b" };
    expect(mocks.listeners.get("quick-chat-shown")).toBeDefined();
    await act(async () => mocks.listeners.get("quick-chat-shown")?.({ payload: null }));
    expect(container.querySelector('button[aria-label="Model seçici"]')?.textContent).toBe("claude");
    expect(mocks.readStoredTarget).toHaveBeenCalledTimes(2);
    expect(mocks.refreshAgents).toHaveBeenCalledOnce();
    expect(mocks.refreshCatalog).toHaveBeenCalledOnce();

    await act(async () => (container.querySelector('button[aria-label="C hedefini seç"]') as HTMLButtonElement).click());
    expect(container.querySelector('button[aria-label="Model seçici"]')?.textContent).toBe("openai");
    mocks.state.storedTarget = { kind: "brand", brand: "codex", model: "target-d" };
    expect(container.querySelector('button[aria-label="Model seçici"]')?.textContent).toBe("openai");

    await act(async () => mocks.listeners.get("quick-chat-shown")?.({ payload: null }));
    expect(container.querySelector('button[aria-label="Model seçici"]')?.textContent).toBe("codex");
    expect(mocks.readStoredTarget).toHaveBeenCalledTimes(3);
    expect(mocks.refreshAgents).toHaveBeenCalledTimes(2);
    expect(mocks.refreshCatalog).toHaveBeenCalledTimes(2);
    await act(async () => mocks.listeners.get("quick-chat-restore")?.({
      payload: {
        text: "Restore draft",
        target: { kind: "brand", brand: "ollama", model: "restore-model" },
      },
    }));
    expect(container.querySelector('button[aria-label="Model seçici"]')?.textContent).toBe("ollama");
    expect((container.querySelector('textarea[aria-label="Mesaj"]') as HTMLTextAreaElement).value).toBe("Restore draft");
  });

  it("reloads agents when shown and replaces a removed stored agent target", async () => {
    const removedAgent = { id: "removed-agent", name: "Removed", brand: "codex", engine: null, disabled: false };
    const currentAgent = { id: "current-agent", name: "Current", brand: "claude", engine: null, disabled: false };
    mocks.state.gatewayAgents = [removedAgent];
    mocks.state.storedTarget = { kind: "agent", agentId: "removed-agent" };
    mocks.refreshAgents.mockResolvedValue([currentAgent]);
    await act(async () => root?.render(<QuickChatWindow />));

    expect(container.querySelector('button[aria-label="Model seçici"]')?.textContent).toBe("removed-agent");
    await act(async () => {
      mocks.listeners.get("quick-chat-shown")?.({ payload: null });
      await Promise.resolve();
    });

    expect(mocks.refreshAgents).toHaveBeenCalledOnce();
    expect(container.querySelector('button[aria-label="Model seçici"]')?.textContent).toBe("current-agent");
  });

  it("reloads the account catalog when shown and resolves a pinned target from the fresh accounts", async () => {
    const account = { id: "fresh-account", brand: "codex", model: null, active: true };
    mocks.state.storedTarget = {
      kind: "brand", brand: "codex", accountId: account.id, model: "selected-model",
    };
    mocks.refreshCatalog.mockResolvedValueOnce({ accounts: [account], current: true });
    await act(async () => root?.render(<QuickChatWindow />));

    await act(async () => {
      mocks.listeners.get("quick-chat-shown")?.({ payload: null });
      await Promise.resolve();
    });

    const picker = container.querySelector('button[aria-label="Model seçici"]') as HTMLButtonElement;
    expect(mocks.refreshCatalog).toHaveBeenCalledOnce();
    expect(picker.dataset.accountId).toBe(account.id);
    expect(picker.dataset.accountCount).toBe("1");
  });

  it("does not keep a pinned target after its account is removed", async () => {
    const removedAccount = { id: "removed-account", brand: "codex", model: null, active: true };
    const refresh = deferred<{ accounts: typeof mocks.state.accounts | null; current: boolean }>();
    mocks.state.accounts = [removedAccount];
    mocks.state.storedTarget = {
      kind: "brand", brand: "codex", accountId: removedAccount.id, model: "selected-model",
    };
    mocks.refreshCatalog.mockReturnValueOnce(refresh.promise);
    await act(async () => root?.render(<QuickChatWindow />));
    expect((container.querySelector('button[aria-label="Model seçici"]') as HTMLButtonElement).dataset.accountId)
      .toBe(removedAccount.id);

    await act(async () => mocks.listeners.get("quick-chat-shown")?.({ payload: null }));
    let picker = container.querySelector('button[aria-label="Model seçici"]') as HTMLButtonElement;
    expect(picker.textContent).toBe("Hedef");
    expect(picker.dataset.accountId).toBeUndefined();

    await act(async () => {
      refresh.resolve({ accounts: [], current: true });
      await refresh.promise;
      await Promise.resolve();
    });

    picker = container.querySelector('button[aria-label="Model seçici"]') as HTMLButtonElement;
    expect(picker.textContent).toBe("Hedef");
    expect(picker.dataset.accountId).toBeUndefined();
  });

  it("clears an old agent and disables sending when a shown refresh fails", async () => {
    const oldAgent = { id: "old-agent", name: "Old", brand: "codex", engine: null, disabled: false };
    mocks.state.gatewayAgents = [oldAgent];
    mocks.state.storedTarget = { kind: "agent", agentId: "old-agent" };
    mocks.refreshAgents.mockResolvedValueOnce(null);
    await act(async () => root?.render(<QuickChatWindow />));
    expect(container.querySelector('button[aria-label="Model seçici"]')?.textContent).toBe("old-agent");

    await act(async () => {
      mocks.listeners.get("quick-chat-shown")?.({ payload: null });
      await Promise.resolve();
    });

    expect(container.querySelector('button[aria-label="Model seçici"]')?.textContent).toBe("Hedef");
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Hızlı sohbetin botu yenilenemedi.");
    const textarea = container.querySelector("textarea") as HTMLTextAreaElement;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
      setter?.call(textarea, "Send this");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const sendButton = container.querySelector('button[aria-label="Gönder"]') as HTMLButtonElement;
    expect(sendButton.disabled).toBe(true);
    await act(async () => {
      (container.querySelector("form") as HTMLFormElement).dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      await Promise.resolve();
    });
    expect(mocks.invoke).not.toHaveBeenCalledWith("quick_chat_submit", expect.anything());
  });

  it("keeps a restored target when the shown refresh finishes later", async () => {
    const refresh = deferred<typeof mocks.state.gatewayAgents | null>();
    mocks.refreshAgents.mockReturnValueOnce(refresh.promise);
    await act(async () => root?.render(<QuickChatWindow />));

    await act(async () => mocks.listeners.get("quick-chat-shown")?.({ payload: null }));
    await act(async () => mocks.listeners.get("quick-chat-restore")?.({
      payload: {
        text: "Restore draft",
        target: { kind: "brand", brand: "ollama", model: "restore-model" },
      },
    }));
    expect(container.querySelector('button[aria-label="Model seçici"]')?.textContent).toBe("ollama");

    await act(async () => {
      refresh.resolve([]);
      await refresh.promise;
      await Promise.resolve();
    });

    expect(container.querySelector('button[aria-label="Model seçici"]')?.textContent).toBe("ollama");
    expect((container.querySelector("textarea") as HTMLTextAreaElement).value).toBe("Restore draft");
    await act(async () => {
      (container.querySelector("form") as HTMLFormElement).dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      await Promise.resolve();
    });
    expect(mocks.invoke).toHaveBeenCalledWith("quick_chat_submit", {
      submission: {
        approvalMode: "ask",
        text: "Restore draft",
        target: { kind: "brand", brand: "ollama", model: "restore-model" },
      },
    });
  });

  it.each([
    { status: "deleted", currentAgents: [] },
    {
      status: "disabled",
      currentAgents: [{ id: "restored-agent", name: "Restored", brand: "codex", engine: null, disabled: true }],
    },
  ] as Array<{ status: string; currentAgents: typeof mocks.state.gatewayAgents }>)
  ("clears a $status restored agent target and disables sending", async ({ currentAgents }) => {
    const refresh = deferred<typeof mocks.state.gatewayAgents | null>();
    const restoredAgent = { id: "restored-agent", name: "Restored", brand: "codex", engine: null, disabled: false };
    mocks.refreshAgents.mockReturnValueOnce(refresh.promise);
    await act(async () => root?.render(<QuickChatWindow />));

    await act(async () => mocks.listeners.get("quick-chat-shown")?.({ payload: null }));
    await act(async () => mocks.listeners.get("quick-chat-restore")?.({
      payload: { text: "Restored draft", target: { kind: "agent", agent: restoredAgent } },
    }));
    await act(async () => {
      refresh.resolve(currentAgents);
      await refresh.promise;
      await Promise.resolve();
    });

    expect(container.querySelector('button[aria-label="Model seçici"]')?.textContent).toBe("Hedef");
    expect((container.querySelector('button[aria-label="Gönder"]') as HTMLButtonElement).disabled).toBe(true);
    await act(async () => {
      (container.querySelector("form") as HTMLFormElement).dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      await Promise.resolve();
    });
    expect(mocks.invoke).not.toHaveBeenCalledWith("quick_chat_submit", expect.anything());
  });

  it("keeps the composer bottom-anchored and measures its open menu above it", async () => {
    await act(async () => root?.render(<QuickChatWindow />));
    await act(async () => flushAnimationFrames());
    const main = container.querySelector("main") as HTMLElement;
    expect(main.classList.contains("items-end")).toBe(true);
    expect(main.classList.contains("items-center")).toBe(false);

    const card = container.querySelector("main > div") as HTMLDivElement;
    const cardHeight = 160;
    const menuHeight = 220;
    const cardTop = window.innerHeight - 12 - cardHeight;
    vi.spyOn(card, "getBoundingClientRect").mockReturnValue({
      x: 0, y: cardTop, top: cardTop, right: 680, bottom: cardTop + cardHeight,
      left: 0, width: 680, height: cardHeight,
      toJSON: () => ({}),
    } as DOMRect);

    const portal = document.createElement("div");
    portal.setAttribute("data-slot", "dropdown-menu-content");
    portal.setAttribute("data-state", "open");
    portal.setAttribute("data-side", "top");
    Object.defineProperty(portal, "scrollHeight", { value: menuHeight });
    vi.spyOn(portal, "getBoundingClientRect").mockReturnValue({
      x: 0, y: cardTop - menuHeight, top: cardTop - menuHeight, right: 300,
      bottom: cardTop, left: 0, width: 300, height: menuHeight,
      toJSON: () => ({}),
    } as DOMRect);
    document.body.appendChild(portal);
    expect(portal.parentElement).toBe(document.body);

    const picker = container.querySelector('button[aria-label="Model seçici"]') as HTMLButtonElement;
    const resizeCallsBeforeOpen = mocks.invoke.mock.calls.filter(([name]) => name === "quick_chat_resize").length;
    await act(async () => picker.click());
    const resizeObserverNotify = resizeObserverCallbacks.at(-1);
    await act(async () => {
      resizeObserverNotify?.();
      resizeObserverNotify?.();
      flushAnimationFrames();
      await Promise.resolve();
      flushAnimationFrames();
    });
    expect(mocks.invoke).toHaveBeenLastCalledWith("quick_chat_resize", {
      height: cardHeight + menuHeight + 24,
    });
    expect(mocks.invoke.mock.calls.filter(([name]) => name === "quick_chat_resize")).toHaveLength(resizeCallsBeforeOpen + 1);

    await act(async () => {
      mocks.listeners.get("quick-chat-hidden")?.({ payload: null });
      mocks.listeners.get("quick-chat-shown")?.({ payload: null });
      await Promise.resolve();
      window.dispatchEvent(new Event("focus"));
    });
    await act(async () => flushAnimationFrames());
    expect(container.querySelector('button[aria-label="Model seçici"]')?.getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(container.querySelector('textarea[aria-label="Mesaj"]'));
    expect(mocks.invoke).toHaveBeenLastCalledWith("quick_chat_resize", { height: 184 });
  });

  it("hides live voice without speech support, a selected target, or when text is present", async () => {
    mocks.dictationSupported = false;
    await act(async () => root?.render(<QuickChatWindow />));
    expect(container.querySelector('button[aria-label="Canlı sesli sohbeti başlat"]')).toBeNull();

    await act(async () => root?.unmount());
    root = createRoot(container);
    mocks.dictationSupported = true;
    mocks.preferredTarget = null;
    mocks.state.storedTarget = null;
    await act(async () => root?.render(<QuickChatWindow />));
    expect(container.querySelector('button[aria-label="Canlı sesli sohbeti başlat"]')).toBeNull();

    await act(async () => root?.unmount());
    root = createRoot(container);
    mocks.preferredTarget = { kind: "brand", brand: "codex", model: "selected-model" };
    mocks.state.storedTarget = { kind: "brand", brand: "codex", model: "selected-model" };
    await act(async () => root?.render(<QuickChatWindow />));
    const textarea = container.querySelector("textarea") as HTMLTextAreaElement;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
      setter?.call(textarea, "typed text");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(container.querySelector('button[aria-label="Canlı sesli sohbeti başlat"]')).toBeNull();
    expect(container.querySelector('button[aria-label="Gönder"]')).not.toBeNull();
  });

  it("hands off a live voice intent with the selected target", async () => {
    await act(async () => root?.render(<QuickChatWindow />));

    await act(async () => {
      (container.querySelector('button[aria-label="Canlı sesli sohbeti başlat"]') as HTMLButtonElement).click();
      await Promise.resolve();
    });

    expect(mocks.invoke).toHaveBeenCalledWith("quick_chat_submit", {
      submission: {
        approvalMode: "ask",
        text: "",
        target: { kind: "brand", brand: "codex", model: "selected-model" },
        liveVoice: true,
      },
    });
  });

  it("keeps the draft until the main window accepts the native handoff", async () => {
    await act(async () => root?.render(<QuickChatWindow />));
    const textarea = container.querySelector("textarea") as HTMLTextAreaElement;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
      setter?.call(textarea, "Start a new chat");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });

    await act(async () => {
      (container.querySelector("form") as HTMLFormElement).dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      await Promise.resolve();
    });

    expect(mocks.invoke).toHaveBeenCalledWith("quick_chat_submit", {
      submission: {
        approvalMode: "ask",
        text: "Start a new chat",
        target: { kind: "brand", brand: "codex", model: "selected-model" },
      },
    });
    expect(textarea.value).toBe("Start a new chat");

    await act(async () => mocks.listeners.get("quick-chat-hidden")?.({ payload: null }));
    expect(textarea.value).toBe("");
  });
  it("restores the selected approval mode and includes it in the main-window handoff", async () => {
    await act(async () => root?.render(<QuickChatWindow />));
    await act(async () => mocks.listeners.get("quick-chat-restore")?.({ payload: {
      text: "Continue draft", target: { kind: "brand", brand: "codex" }, approvalMode: "full_auto",
    } }));
    expect(container.querySelector('button[aria-label^="İzin hazır ayarı"]')?.textContent).toContain("Tam otomatik");
    await act(async () => (container.querySelector("form") as HTMLFormElement).dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    expect(mocks.invoke).toHaveBeenCalledWith("quick_chat_submit", { submission: {
      text: "Continue draft", target: { kind: "brand", brand: "codex" }, approvalMode: "full_auto",
    } });
  });
  // H5.1f: a quick chat has no plan mode, so its permission picker offers the three modes only, and the handoff
  // carries the mode chosen there.
  it("offers no Plan in the permission picker and hands over the mode chosen there", async () => {
    await act(async () => root?.render(<QuickChatWindow />));
    await act(async () => mocks.listeners.get("quick-chat-restore")?.({ payload: {
      text: "Quick draft", target: { kind: "brand", brand: "claude" },
    } }));
    const trigger = container.querySelector<HTMLButtonElement>('button[aria-label^="İzin hazır ayarı"]')!;
    await act(async () => trigger.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true })));
    const options = [...document.querySelectorAll<HTMLElement>('[role="menuitemradio"]')];
    expect(options.map((option) => option.querySelector(".font-medium")?.textContent)).toEqual(
      ["Her seferinde sor", "Benim için onayla", "Tam otomatik"]);
    expect(document.querySelector('[data-testid="approval-option-icon-plan"]')).toBeNull();
    await act(async () => options[1].click());
    await act(async () => (container.querySelector("form") as HTMLFormElement).dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    expect(mocks.invoke).toHaveBeenCalledWith("quick_chat_submit", { submission: expect.objectContaining({
      text: "Quick draft", approvalMode: "auto_risky",
    }) });
    expect(mocks.invoke.mock.calls.find((call) => call[0] === "quick_chat_submit")?.[1].submission).not.toHaveProperty("planMode");
  });

});
