import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Project } from "@/lib/api";

const mocks = vi.hoisted(() => ({ invoke: vi.fn(), pickFolder: vi.fn(), apiJson: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class {} }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => undefined), emit: vi.fn() }));
vi.mock("@/lib/folder-picker", () => ({ pickFolder: mocks.pickFolder }));
vi.mock("@/lib/api", async () => ({ ...await vi.importActual<typeof import("@/lib/api")>("@/lib/api"), apiJson: mocks.apiJson }));

import { ContextBar, composerAccountHint } from "@/components/app/chat-screen";
import { FOLDERS_CHANGED_EVENT, addFolderFromComputer, forgetAddedFolders, useFolders } from "@/lib/add-folder";

const HOME = "C:\\Users\\test";
const project = (id: number, repo_path: string): Project => ({ id, name: `p${id}`, repo_path, vault_note: "" });
let root: Root, container: HTMLDivElement;
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  vi.clearAllMocks();
  mocks.invoke.mockImplementation(async (command: string) => command === "desktop_home_dir" ? HOME : undefined);
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
});
afterEach(async () => { await act(async () => { root.unmount(); }); document.body.innerHTML = ""; });

async function chooseInBar(projects: Project[], onProject: (project: Project | null) => void) {
  await act(async () => { root.render(<ContextBar project={null} projects={projects} adhocWorkdir={null} branch={null} locked={false}
    missingProject={false} onProject={onProject} />); });
  const trigger = document.querySelector<HTMLButtonElement>("button")!;
  await act(async () => { trigger.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, button: 0, ctrlKey: false })); trigger.click(); });
  const item = Array.from(document.querySelectorAll<HTMLElement>('[role="menuitem"]')).find((entry) => entry.textContent === "Bilgisayardan klasör seç")!;
  await act(async () => { item.click(); });
  await act(async () => { await Promise.resolve(); });
}

it("adds a folder from the chat's menu when none was added before", async () => {
  const added = project(70, "D:\\work\\site");
  mocks.pickFolder.mockResolvedValue("D:\\work\\site");
  mocks.apiJson.mockResolvedValue(added);
  const onProject = vi.fn(), changed = vi.fn();
  window.addEventListener(FOLDERS_CHANGED_EVENT, changed, { once: true });
  await chooseInBar([], onProject);
  expect(mocks.apiJson).toHaveBeenCalledExactlyOnceWith("backend", "POST", "/projects", { name: "site", repo_path: "D:\\work\\site", vault_note: "site" });
  expect(onProject).toHaveBeenCalledWith(added);
  expect(changed).toHaveBeenCalledTimes(1);

  // Usable at once, before the lists are read again; gone from here once they are.
  let seen: number[] = [];
  function Probe() { seen = useFolders([]).map((entry) => entry.id); return null; }
  await act(async () => { root.render(<Probe />); });
  expect(seen).toEqual([70]);
  await act(async () => { forgetAddedFolders([70]); });
  expect(seen).toEqual([]);
});

it("uses the added folder with the same path and says why another one can't be used", async () => {
  const known = project(71, "d:/Work/site");
  mocks.pickFolder.mockResolvedValueOnce("D:\\work\\site");
  await expect(addFolderFromComputer([known])).resolves.toBe(known);
  mocks.pickFolder.mockResolvedValueOnce(null);
  await expect(addFolderFromComputer([])).resolves.toBeNull();
  mocks.pickFolder.mockResolvedValueOnce("C:\\Windows");
  const onProject = vi.fn();
  await chooseInBar([], onProject);
  expect(document.querySelector('[role="alert"]')?.textContent).toContain("Bu klasörde çalışılamaz.");
  expect(onProject).not.toHaveBeenCalled();
  expect(mocks.apiJson).not.toHaveBeenCalled();
});

it("tells a new person to connect an account, once the accounts are known", () => {
  const catalog = { providers: [], accounts: [], loaded: true, accountsLoaded: true };
  expect(composerAccountHint(null, { ...catalog, accountsLoaded: false })).toBeNull();
  expect(composerAccountHint(null, catalog)).toContain("bir hesap bağla");
  expect(composerAccountHint(null, catalog, true)).toBe("Bu sunucuda bağlı bir hesap yok.");
  const account = { id: "a", brand: "claude", model: null, active: true, in_cooldown: false, cooldown_until: null };
  expect(composerAccountHint(null, { ...catalog, accounts: [account] })).toBeNull();
  expect(composerAccountHint({ kind: "brand", brand: "codex" }, { ...catalog, accounts: [account] })).toContain("hesabı bağlı değil");
});
