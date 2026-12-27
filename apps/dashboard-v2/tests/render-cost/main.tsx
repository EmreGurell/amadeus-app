// A long synthetic chat drawn by the app's real transcript and composer frame, for measure.swift. Hash parameters:
//   items=2500   transcript length
//   running=1    the last turn is running (0: everything finished)
//   avatar=custom  the agent has its own animated avatar instead of a brand logo
//   off=beam,…   switches one animation off, to find out which one costs what
import "@/index.css";
import { createRoot } from "react-dom/client";
import { ChatMessages } from "@/components/app/chat-messages";
import { ComposerEffects } from "@/components/app/chat-screen";
import { SidebarChatLeading } from "@/components/app/sidebar-chat-brand";
import type { AssistantIdentity } from "@/components/app/message-parts";
import type { ChatSubagentsResponse } from "@/hooks/use-subagents";
import type { TranscriptItem } from "@/lib/transcript";
import { CHARACTER_PRESETS } from "@/lib/bot-character-presets";

const params = new URLSearchParams(location.hash.slice(1));
const count = Number(params.get("items") ?? 2500);
const running = params.get("running") !== "0";
const off = new Set((params.get("off") ?? "").split(",").filter(Boolean));

const OFF_CSS: Record<string, string> = {
  beam: "[data-beam], [data-beam]::before, [data-beam]::after, .composer-beam-light * { animation: none !important }",
  label: ".bui-loader-label, .bui-loader-shine, .bui-loader-shine::before { animation: none !important }",
  cells: ".bui-loader-cell { animation: none !important }",
  pulse: ".motion-safe\\:animate-pulse, .animate-pulse { animation: none !important }",
  spin: ".animate-spin { animation: none !important }",
  // What-if trials rather than animations: how much each kind of layer costs.
  svgClip: "[role=log] svg { overflow: visible !important }",
  svgTransform: "[role=log] svg { transform: none !important }",
  relative: "[role=log] .relative { position: static !important }",
  // The app skips off-screen turns (offscreen-turns.tsx); this draws them all again, for the comparison.
  noSkip: "[data-chat-turn-skip] { content-visibility: visible !important }",
};

const COMMAND_OUTPUT = Array.from({ length: 40 }, (_, line) => `ok   package/${line}   0.${line}s`).join("\n");
const REPLY = "Değişiklik hazır. `parse` artık boş girdiyi kabul ediyor.\n\n```ts\nexport function parse(input: string) {\n  return input.trim().split(\",\");\n}\n```\n\n| Dosya | Durum |\n|---|---|\n| a.ts | tamam |\n| b.ts | tamam |\n\n- Testler geçti\n- Tip denetimi temiz";

function transcript(): TranscriptItem[] {
  const items: TranscriptItem[] = [];
  let turn = 0;
  while (items.length < count) {
    const id = `t${turn}`;
    items.push({ id: `${id}:user`, kind: "user", text: `${turn}. istek: testleri çalıştır ve düzelt` });
    for (let call = 0; call < 12; call += 1) {
      const failed = call % 6 === 5;
      items.push(call % 4 === 3
        ? { id: `${id}:${call}`, kind: "tool", tool: "Edit", callId: `${id}:${call}`, completed: true, output: "ok",
          input: { file_path: `/repo/src/file-${call}.ts`, old_string: "const a = 1;", new_string: "const a = 2;\nconst b = 3;" } }
        : { id: `${id}:${call}`, kind: "tool", tool: "Bash", callId: `${id}:${call}`, completed: true, isError: failed,
          code: failed ? "1" : "0", input: { command: `go test ./internal/pkg${call}`, description: `Paket ${call}` }, output: COMMAND_OUTPUT });
      if (call % 6 === 2) items.push({ id: `${id}:text${call}`, kind: "text", text: "Sonraki adıma geçiyorum." });
    }
    items.push({ id: `${id}:reply`, kind: "text", text: REPLY });
    items.push({ id: `${id}:done`, kind: "done", inputTokens: 1200, outputTokens: 340 });
    turn += 1;
  }
  if (!running) return items;
  items.push({ id: "live:user", kind: "user", text: "son istek" });
  for (let call = 0; call < 4; call += 1) {
    items.push({ id: `live:${call}`, kind: "tool", tool: "Bash", callId: `live:${call}`, completed: call < 3,
      ...(call < 3 ? { code: "0", output: COMMAND_OUTPUT } : {}), input: { command: "go test ./...", description: `Canlı ${call}` } });
  }
  return items;
}

// `away=1`: the reader has scrolled to the top, so the running turn is out of view.
if (params.get("away") === "1") {
  setTimeout(() => {
    const scroller = document.querySelector("[data-chat-turn]")!.parentElement!.parentElement!;
    scroller.dispatchEvent(new WheelEvent("wheel", { deltaY: -400, bubbles: true }));
    scroller.scrollTop = 0;
  }, 3000);
}

const items = transcript();
const subagents = { room: null, root_agent_id: "", delivered_seq: 0, pending: [], subagents: [] } as unknown as ChatSubagentsResponse;
const noop = () => {};

const style = document.createElement("style");
style.textContent = [...off].map((name) => OFF_CSS[name] ?? "").join("\n");
document.head.appendChild(style);

// `avatar=custom`: an agent with its own character, which moves in the running turn. The desktop bridge
// that would load it is stood in for.
const custom = params.get("avatar") === "custom";
(window as unknown as { __TAURI_INTERNALS__: unknown }).__TAURI_INTERNALS__ = {
  invoke: async (command: string) => command === "agent_avatar" ? { kind: "character", definition: CHARACTER_PRESETS[0] } : null,
};
const assistant = (custom ? { label: "Test", agent: { id: "bench", name: "Test", brand: "claude", engine: null, disabled: false } }
  : { label: "Claude", brand: "claude" }) as AssistantIdentity;

const page = createRoot(document.getElementById("root")!);
const startedAt = Date.now();
const draw = (items: TranscriptItem[]) => page.render(<div className="flex h-full">
  <aside className="w-56 shrink-0 p-4">
    <div className="sidebar-scroll"><SidebarChatLeading brand="claude" status={running ? "running" : "idle"} statusSlot /></div>
  </aside>
  {/* The same nesting as chat-screen.tsx: the rail is drawn into the pane, beside the column. */}
  <main data-chat-pane="" className="relative flex min-h-0 min-w-0 flex-1 flex-row">
  <div className="flex min-h-0 min-w-0 flex-1 flex-col" style={{ paddingLeft: 24, paddingRight: 24 }}>
    <ChatMessages workspaceScope="bench" items={items} loading={false} sending={running} turnStartedAt={startedAt} approvalPending={[]}
      assistant={assistant}canRetry canEditMessages={!running} decideApproval={noop}
      onRetry={noop} onForkEdit={noop} onForkBranch={noop} agents={[]} subagents={subagents} subagentEvents={[]}
      deliveryLimitReached={false} deliveryDisabled={false} onDeliverPending={noop} onOpenSubagents={noop} onEditingChange={noop} />
    <div data-chat-composer-dock="" className="mx-auto w-full max-w-[1000px] shrink-0 px-4 pb-6">
      <ComposerEffects turnActive={running}>
        <textarea className="block h-28 w-full resize-none rounded-[22px] bg-composer-surface p-4 text-[13px]" defaultValue="Mesaj" />
      </ComposerEffects>
    </div>
  </div>
  </main>
</div>);
draw(items);

/** For a PROBE script: appends to the chat as a running turn would. */
let grown = items;
(window as unknown as { grow: (added: TranscriptItem[]) => void }).grow = (added) => {
  const ids = new Set(added.map((item) => item.id));
  grown = [...grown.filter((item) => !ids.has(item.id)), ...added];
  draw(grown);
};

/** Read by measure.swift: what is on the page and which animations run. */
(window as unknown as { report: () => string }).report = () => {
  const all = [...document.querySelectorAll<HTMLElement>("*")];
  const styles = all.map((element) => getComputedStyle(element));
  const names: Record<string, number> = {};
  for (const animation of document.getAnimations()) {
    if (animation.playState !== "running" || animation.effect?.getComputedTiming().iterations !== Infinity) continue;
    const name = ((animation as CSSAnimation).animationName ?? "waapi").replace(/(beam-[a-z-]+?)-_?r.*$/i, "$1");
    names[name] = (names[name] ?? 0) + 1;
  }
  const matches = (test: (style: CSSStyleDeclaration) => boolean) => styles.filter(test).length;
  return JSON.stringify({
    items: items.length, elements: all.length, infinite: names,
    scrollers: matches((style) => /auto|scroll/.test(style.overflowX + style.overflowY)),
    overflowing: all.filter((element, index) => /auto|scroll/.test(styles[index]!.overflowX + styles[index]!.overflowY)
      && (element.scrollHeight > element.clientHeight || element.scrollWidth > element.clientWidth)).length,
    sticky: matches((style) => style.position === "sticky"),
    transform: matches((style) => style.transform !== "none"),
    opacity: matches((style) => style.opacity !== "1"),
    filter: matches((style) => style.filter !== "none"),
    backdrop: matches((style) => ((style as unknown as Record<string, string>).webkitBackdropFilter ?? style.backdropFilter ?? "none") !== "none"),
    positioned: matches((style) => style.position !== "static"),
  });
};
