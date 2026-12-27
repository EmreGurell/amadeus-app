import { act } from "react";
import { createRoot } from "react-dom/client";
import { ProjectActivityBadge } from "@/components/app/app-sidebar";
import { SidebarChatLeading } from "@/components/app/sidebar-chat-brand";

function render(node: React.ReactNode) {
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  act(() => root.render(node));
  return { container, unmount: () => { act(() => root.unmount()); container.remove(); } };
}

describe("ProjectActivityBadge", () => {
  it("çalışan ve onay bekleyen sayısını Türkçe etiketler", () => {
    const { container, unmount } = render(<ProjectActivityBadge counts={{ working: 2, awaitingApproval: 1 }} />);
    const badge = container.querySelector("[data-project-activity]")!;
    expect(badge.getAttribute("aria-label")).toBe("2 çalışıyor, 1 onay bekliyor");
    expect(badge.querySelector("svg")).not.toBeNull();
    unmount();
  });
  it("etkinlik yoksa hiçbir şey çizmez", () => {
    const { container, unmount } = render(<ProjectActivityBadge counts={{ working: 0, awaitingApproval: 0 }} />);
    expect(container.querySelector("[data-project-activity]")).toBeNull();
    unmount();
  });
});

describe("SidebarChatLeading status", () => {
  it.each(["running", "awaiting"] as const)("%s durumunu avatarın solundaki slotta çizer", (status) => {
    const { container, unmount } = render(<SidebarChatLeading brand="claude" statusSlot status={status} />);
    const slot = container.querySelector("[data-chat-status-slot]")!;
    expect(slot.querySelector(`[data-chat-status="${status}"]`)).not.toBeNull();
    expect(slot.nextElementSibling?.querySelector("[data-chat-status]") ?? slot.nextElementSibling?.getAttribute("data-chat-status")).toBeFalsy();
    unmount();
  });
  it("idle durumunda slot boş ama yer tutar", () => {
    const { container, unmount } = render(<SidebarChatLeading brand="claude" statusSlot />);
    expect(container.querySelector("[data-chat-status-slot]")).not.toBeNull();
    expect(container.querySelector("[data-chat-status]")).toBeNull();
    unmount();
  });
  it("slot istenmediyse yalnız avatarı çizer", () => {
    const { container, unmount } = render(<SidebarChatLeading brand="claude" status="running" />);
    expect(container.querySelector("[data-chat-status-slot]")).toBeNull();
    unmount();
  });
});
