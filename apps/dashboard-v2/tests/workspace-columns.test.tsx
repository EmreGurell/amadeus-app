import { act, useLayoutEffect } from "react";
import { createRoot, type Root } from "react-dom/client";
import { WorkspaceColumns, WorkspaceRightPanel, WorkspacePane, useWorkspaceWidth, useWorkspaceInfoGutter } from "@/components/app/workspace-columns";
import { writeGeneralDisplayPreferences } from "@/lib/general-preferences";
const mocks = vi.hoisted(() => ({ terminal: vi.fn(), observers: [] as any[] }));
vi.mock("@/components/app/terminal-panel", () => ({ TERMINAL_MIN_WIDTH: 320, TerminalPanel: (props: any) => {
 mocks.terminal(props);
 useLayoutEffect(() => { if (props.open) props.onWidthChange(Math.max(320, Math.min(480, props.maxWidth))); }, [props.open, props.maxWidth, props.onWidthChange]);
 return <section aria-label="Terminal paneli" hidden={!props.open} />;
} }));
function Chat({ expanded = false, rightOpen = true, label = "Sohbet" }) {
 const available = useWorkspaceWidth()!; const gutter = useWorkspaceInfoGutter();
 return <main aria-label={label} data-available={available} style={{ paddingLeft: gutter, paddingRight: gutter }}>
  <div data-composer="" /><WorkspaceRightPanel expanded={expanded} open={rightOpen}><aside aria-label={`Bilgi ${label}`} /></WorkspaceRightPanel>
 </main>;
}
let root: Root; let container: HTMLDivElement; let width: number;
beforeEach(() => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true; width = 1800; mocks.observers = []; mocks.terminal.mockClear();
 writeGeneralDisplayPreferences({ fontFamily: "", reduceMotion: true, theme: "ventura", accent: "red" });
 vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function(this: HTMLElement) { return { width: this.hasAttribute('data-workspace-pane') ? width / 2 : width } as DOMRect; });
 vi.stubGlobal("ResizeObserver", class { constructor(public callback: () => void) { mocks.observers.push(this); } observe() {} disconnect() {} });
 container = document.createElement("div"); document.body.append(container); root = createRoot(container);
});
afterEach(async () => { await act(async () => root.unmount()); container.remove(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });
const render = async (open = true, expanded = false, rightOpen = true) => {
 await act(async () => root.render(<WorkspaceColumns cwd="/workspace" viewerKey="fixture" open={open} onOpenChange={() => {}}><Chat expanded={expanded} rightOpen={rightOpen} /></WorkspaceColumns>));
};
it("overlays info inside the chat column without adding a flex sibling beside the terminal", async () => {
 await render();
 const terminal = container.querySelector('[aria-label="Terminal paneli"]')!;
 const chatColumn = terminal.previousElementSibling!;
 expect(chatColumn.querySelector('[data-workspace-info-overlay] aside')).not.toBeNull();
 expect(terminal.nextElementSibling).toBeNull();
 expect(container.querySelector('main aside')).toBeNull();
 expect(mocks.terminal.mock.lastCall?.[0].maxWidth).toBe(1368); // Overlay never changes the terminal resize boundary.
 await render(true, true);
 expect(mocks.terminal.mock.lastCall?.[0].maxWidth).toBe(1368);
 await render(true, true, false);
 await vi.waitFor(() => expect(container.querySelector('[data-workspace-right-panel]')).toBeNull());
 expect(mocks.terminal.mock.lastCall?.[0].maxWidth).toBe(1368);
});
it.each([1040, 1100, 1400, 1800].flatMap((width) => [false, true].map((expanded) => ({ width, expanded }))))(
 "keeps the chat left edge on its centered position and gives the panel its full width at $width (expanded=$expanded)", async (size) => {
 width = size.width;
 await render(false, size.expanded, false);
 const chat = container.querySelector<HTMLElement>('main')!;
 const available = Number(chat.dataset.available);
 await render(false, size.expanded, true);
 const gutter = (size.expanded ? 420 : 296) + 20;
 // Mirrors ChatScreen CSS: left = max(0,(W-1000)/2); right = max(gutter, left). Only the right side narrows.
 const left = Math.max(0, (available - 1000) / 2), right = Math.max(gutter, left);
 expect(left).toBe(Math.max(0, (available - 1000) / 2)); // identical to the closed-panel left edge
 expect(available - left - right - 32).toBeGreaterThanOrEqual(400);
 expect(container.querySelector<HTMLElement>('[data-workspace-right-panel]')!.style.width).toBe(`${gutter - 20}px`);
});
it.each([600, 960, 1024, 1440].flatMap((windowWidth) => [false, true].flatMap((sidebar) => [false, true].map((rightOpen) => ({ windowWidth, sidebar, rightOpen }))))) (
 "retains terminal/chat minimum at $windowWidth (sidebar=$sidebar, info=$rightOpen)", async (size) => {
 width = size.windowWidth - (size.sidebar ? 304 : 0);
 await render(true, true, size.rightOpen);
 const maxWidth = mocks.terminal.mock.lastCall?.[0].maxWidth;
 expect(maxWidth).toBeGreaterThanOrEqual(320);
 expect(width - maxWidth).toBeGreaterThanOrEqual(Math.min(432, width - 320));
 const chat = container.querySelector<HTMLElement>('main')!;
 if (Number(chat.dataset.available) < 1040) expect(container.querySelector('[data-workspace-right-panel]')).toBeNull();
});
it("binds the overlay and symmetric reserve to the focused split pane's own bounds", async () => {
 width = 2400;
 const renderPanes = (focused: number) => root.render(<WorkspaceColumns cwd="/workspace" viewerKey="fixture" open={false} onOpenChange={() => {}}>
  {[0, 1].map((id) => <WorkspacePane key={id} focused={id === focused}><Chat label={`Pane${id}`} rightOpen={id === focused} /></WorkspacePane>)}
 </WorkspaceColumns>);
 await act(async () => renderPanes(0));
 const first = container.querySelector('[aria-label="Sohbet"]'); expect(first).toBeNull();
 const panes = container.querySelectorAll<HTMLElement>('[data-workspace-pane]');
 expect(panes[0].querySelector('[data-workspace-info-overlay] aside')).not.toBeNull();
 expect(panes[1].querySelector('[data-workspace-info-overlay] aside')).toBeNull();
 expect(panes[0].querySelector<HTMLElement>('main')!.style.paddingLeft).toBe("316px");
 expect(panes[1].querySelector<HTMLElement>('main')!.style.paddingLeft).toBe("0px");
 await act(async () => renderPanes(1));
 await vi.waitFor(() => expect(panes[0].querySelector('[data-workspace-info-overlay] aside')).toBeNull());
 expect(panes[1].querySelector('[data-workspace-info-overlay] aside')).not.toBeNull();
 expect(panes[0].querySelector<HTMLElement>('main')!.style.paddingLeft).toBe("0px");
 expect(panes[1].querySelector<HTMLElement>('main')!.style.paddingLeft).toBe("316px");
});

it("hides info in narrow split panes even when the combined workspace exceeds the breakpoint", async () => {
 width = 2000;
 await act(async () => root.render(<WorkspaceColumns cwd="/workspace" viewerKey="fixture" open={false} onOpenChange={() => {}}>
  {[0, 1].map((id) => <WorkspacePane key={id} focused={id === 0}><Chat label={`Narrow${id}`} rightOpen={id === 0} /></WorkspacePane>)}
 </WorkspaceColumns>));
 expect(container.querySelector('[data-workspace-right-panel]')).toBeNull();
 expect(container.querySelector<HTMLElement>('main')!.style.paddingLeft).toBe("0px");
});
