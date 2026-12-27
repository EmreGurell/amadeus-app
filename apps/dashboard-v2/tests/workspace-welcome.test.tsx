import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { WorkspaceWelcome } from "@/components/app/workspace-welcome";

let root: Root, host: HTMLDivElement;
const heading = () => host.querySelector("h2")?.textContent;
const options = () => [...document.querySelectorAll<HTMLElement>('[role="menuitemradio"]')];

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  Element.prototype.scrollIntoView = () => {};
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  document.body.innerHTML = ""; vi.unstubAllGlobals();
});

it("asks one plain question without a project, with no logo", async () => {
  await act(async () => root.render(<WorkspaceWelcome projectName="  " />));
  expect(heading()).toBe("Ne üzerinde çalışalım?");
  expect(host.querySelector("img, button")).toBeNull();
});

it("names the project, as plain text where it cannot be changed", async () => {
  await act(async () => root.render(<WorkspaceWelcome projectName="  Demo uygulama  " />));
  expect(heading()).toBe("Demo uygulama için ne yapalım?");
  expect(host.querySelector("button")).toBeNull();
});

it("switches the project from its name", async () => {
  const onSelect = vi.fn();
  await act(async () => root.render(<WorkspaceWelcome projectName="Demo"
    projectMenu={{ options: [{ id: 1, name: "Demo" }, { id: 2, name: "Site" }], selectedId: 1, onSelect }} />));
  expect(heading()).toBe("Demo için ne yapalım?");
  const open = () => act(async () => {
    host.querySelector("button")!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
  });
  await open();
  expect(options().map((option) => [option.textContent, option.getAttribute("aria-checked")]))
    .toEqual([["Demo", "true"], ["Site", "false"], ["Klasörsüz", "false"]]);
  await act(async () => options()[1].click());
  expect(onSelect).toHaveBeenLastCalledWith(2);
  await open();
  await act(async () => options()[2].click());
  expect(onSelect).toHaveBeenLastCalledWith(null);
});
