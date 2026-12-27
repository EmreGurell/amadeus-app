import { writeGeneralDisplayPreferences } from "@/lib/general-preferences";
import { act } from "react";
import { createRoot } from "react-dom/client";
import { WorkspaceTabs } from "@/components/app/workspace-tabs";
it("selects, closes and creates tabs without issuing a turn stop", async () => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 const node = document.createElement("div"); document.body.append(node); const root = createRoot(node);
 const onSelect = vi.fn(), onClose = vi.fn(), onNew = vi.fn();
 const tab = { page: "chat" as const, sessionId: 42 };
 await act(async () => root.render(<WorkspaceTabs tabs={[tab]} active="session:42" sessions={[]} streaming={new Set([42])} onSelect={onSelect} onClose={onClose} onNew={onNew} />));
 expect(node.querySelector('[role="tab"]')?.getAttribute("aria-selected")).toBe("true");
 expect(node.querySelector('[aria-label="Çalışıyor"]')).not.toBeNull();
 await act(async () => (node.querySelector('[role="tab"]') as HTMLElement).click());
 await act(async () => (node.querySelector('[title="Sekmeyi kapat"]') as HTMLElement).click());
 await act(async () => (node.querySelector('[aria-label="Yeni sohbet sekmesi"]') as HTMLElement).click());
 expect(onSelect).toHaveBeenCalledWith(tab); expect(onClose).toHaveBeenCalledWith(tab); expect(onNew).toHaveBeenCalledOnce();
 await act(async () => root.unmount()); node.remove();
});

it("honors the app reduced-motion setting when the OS preference is off", async () => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
 writeGeneralDisplayPreferences({ fontFamily: "", reduceMotion: true, theme: "ventura", accent: "red" });
 const node = document.createElement("div"); document.body.append(node); const root = createRoot(node);
 try {
  await act(async () => root.render(<WorkspaceTabs tabs={[{ page: "chat", sessionId: null, draftId: 3 }]} active="draft:3" sessions={[]} streaming={new Set()} onSelect={() => {}} onClose={() => {}} onNew={() => {}} />));
  const item = node.querySelector<HTMLElement>(".workspace-tabs__item")!;
  expect(item.style.opacity).toBe("1");
  expect(item.style.transform).not.toContain("-3px");
 } finally {
  await act(async () => root.unmount()); node.remove();
  writeGeneralDisplayPreferences({ fontFamily: "", reduceMotion: false, theme: "ventura", accent: "red" });
  vi.unstubAllGlobals();
 }
});

it("supports keyboard tab reordering independently from selection", async () => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 const node = document.createElement("div"); document.body.append(node); const root = createRoot(node);
 const onReorder = vi.fn(), onSelect = vi.fn();
 try {
  await act(async () => root.render(<WorkspaceTabs tabs={[{ page: "chat", sessionId: 11 }, { page: "chat", sessionId: 12 }]} active="session:12" sessions={[]} streaming={new Set()} onSelect={onSelect} onClose={() => {}} onNew={() => {}} onReorder={onReorder} />));
  await act(async () => (node.querySelectorAll('[role="tab"]')[1] as HTMLElement).dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", altKey: true, shiftKey: true, bubbles: true, cancelable: true })));
  expect(onReorder).toHaveBeenCalledWith("session:12", 0);
  expect(onSelect).not.toHaveBeenCalled();
 } finally { await act(async () => root.unmount()); node.remove(); }
});

it("keeps secondary workspace actions keyboard reachable with their accessible labels", async () => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 const node = document.createElement("div"); document.body.append(node); const root = createRoot(node);
 const tab = { page: "chat" as const, sessionId: 42 };
 const onSplit = vi.fn(), onDetach = vi.fn();
 try {
  await act(async () => root.render(<WorkspaceTabs tabs={[tab]} active="session:42" sessions={[]} streaming={new Set()} onSelect={() => {}} onClose={() => {}} onNew={() => {}} onSplit={onSplit} onDetach={onDetach} />));
  const split = node.querySelector<HTMLButtonElement>('[aria-label="Sohbeti sağ panele böl"]')!;
  const detach = node.querySelector<HTMLButtonElement>('[aria-label="Sohbeti ayrı pencerede aç"]')!;
  split.focus(); expect(document.activeElement).toBe(split);
  await act(async () => split.click());
  detach.focus(); expect(document.activeElement).toBe(detach);
  await act(async () => detach.click());
  expect(onSplit).toHaveBeenCalledWith(tab); expect(onDetach).toHaveBeenCalledWith(tab);
  expect(node.querySelector('[aria-label="Yeni sohbet sekmesi"]')?.closest('.workspace-tabs__secondary')).toBeNull();
 } finally { await act(async () => root.unmount()); node.remove(); }
});
