import { act } from "react";
import { createRoot } from "react-dom/client";
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSub, DropdownMenuSubContent,
  DropdownMenuSubTrigger, DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";

// The thread menu's "Projeye taşı" submenu was clipped away: SubContent rendered inside the parent
// menu's own overflow container instead of being portaled out of it.
vi.mock("@/lib/native-overlay", () => ({ acquireOverlay: () => ({ pending: false, ready: Promise.resolve(), release: () => {} }) }));

const key = (node: Element, k: string) => node.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true }));
const tick = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 30)); });

it("renders a submenu outside the menu that opened it", async () => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const host = document.createElement("div"); document.body.append(host); const root = createRoot(host);
  await act(async () => root.render(
    <DropdownMenu defaultOpen>
      <DropdownMenuTrigger>menü</DropdownMenuTrigger>
      <DropdownMenuContent>
        <DropdownMenuSub>
          <DropdownMenuSubTrigger>Projeye taşı</DropdownMenuSubTrigger>
          <DropdownMenuSubContent><DropdownMenuItem>Proje A</DropdownMenuItem></DropdownMenuSubContent>
        </DropdownMenuSub>
      </DropdownMenuContent>
    </DropdownMenu>));
  await tick();
  const trigger = [...document.querySelectorAll("[role=menuitem]")].find((el) => el.textContent === "Projeye taşı")!;
  expect(trigger).toBeTruthy();
  await act(async () => { (trigger as HTMLElement).focus(); key(trigger, "ArrowRight"); });
  await tick();
  const item = [...document.querySelectorAll("[role=menuitem]")].find((el) => el.textContent === "Proje A")!;
  expect(item).toBeTruthy();
  const sub = item.closest('[data-slot="dropdown-menu-sub-content"]')!;
  const parent = document.querySelector('[data-slot="dropdown-menu-content"]')!;
  // Inside the parent menu it is clipped by that menu's overflow; it must live in its own portal.
  expect(parent.contains(sub)).toBe(false);
  await act(async () => root.unmount()); host.remove();
});
