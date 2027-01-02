import { act } from "react";
import { createRoot } from "react-dom/client";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { botPortrait } from "@/lib/bot-portraits";
import type { Agent } from "@/lib/api";

const mocks = vi.hoisted(() => ({ stored: null as unknown }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(async () => mocks.stored) }));

const file = (id: string) => botPortrait(id).split("/").pop()!.replace(/\.webp.*$/u, "").replace(/^.*?(\w+)$/u, "$1");
const agent = (id: string, name = id) => ({ id, name, brand: "claude", engine: null, disabled: false }) as Agent;

describe("botPortrait", () => {
  it.each([
    ["amadeus", "sef"], ["architect", "mimar"], ["coder", "yazilimci"], ["yazilimci", "yazilimci"], ["reviewer", "denetci"],
    ["qa", "test"], ["devops", "sistem"], ["designer", "tasarimci"], ["product", "urun"], ["researcher", "arastirmaci"],
    ["librarian", "kutuphaneci"], ["marketer", "pazarlamaci"], ["copywriter", "metin"], ["chief-of-staff", "ozelkalem"],
    ["companion", "sohbet"], ["influencer", "sosyal"], ["satis-elemani", "satis"], ["ik-uzmani", "ik"],
    ["kisisel-asistan", "asistan"], ["gelistirici", "yazilimci"], ["kontrolcu", "denetci"], ["kariyer", "ik"],
    ["youtube", "sosyal"], ["firsatlar", "satis"],
  ])("maps %s to %s", (id, name) => {
    expect(botPortrait(id)).toContain(`/${name}.webp`);
  });

  it("ignores case and a -2 suffix", () => {
    expect(botPortrait("CODER")).toBe(botPortrait("coder"));
    expect(botPortrait("satis-elemani-2")).toBe(botPortrait("satis-elemani"));
    expect(botPortrait("Ik-Uzmani-13")).toBe(botPortrait("ik-uzmani"));
  });

  it("gives every other id, including new-agent and pilot, the star", () => {
    for (const id of ["new-agent", "pilot", "my-bot", ""]) expect(botPortrait(id)).toContain("/yildiz.webp");
    expect(file("x")).toBe("yildiz");
  });
});

describe("AgentAvatar portrait", () => {
  async function render(node: React.ReactNode) {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    const container = document.createElement("div");
    document.body.appendChild(container);
    await act(async () => { createRoot(container).render(node); });
    await act(async () => { await Promise.resolve(); });
    return container;
  }

  it("replaces the letter fallback with the portrait", async () => {
    mocks.stored = null;
    const container = await render(<AgentAvatar agent={agent("reviewer", "Denetçi")} size={64} />);
    const img = container.querySelector("img")!;
    expect(img.getAttribute("src")).toContain("/denetci.webp");
    expect(img.getAttribute("alt")).toBe("Denetçi avatarı");
    expect(img.getAttribute("draggable")).toBe("false");
    expect(img.className).toContain("object-cover");
    expect(img.className).toContain("rounded");
    expect(img.style.width).toBe("64px");
  });

  it("keeps a stored image avatar ahead of the portrait", async () => {
    mocks.stored = { kind: "image", dataUrl: "data:image/png;base64,AAAA" };
    const container = await render(<AgentAvatar agent={agent("stored-one")} />);
    expect(container.querySelector("img")?.getAttribute("src")).toBe("data:image/png;base64,AAAA");
  });

  it("keeps the raw brand logo ahead of the portrait", async () => {
    mocks.stored = null;
    const container = await render(<AgentAvatar agent={{ ...agent("claude"), rawBrand: "claude" } as Agent} />);
    expect(container.querySelector("img")).toBeNull();
    expect(container.querySelector('[aria-label$="marka avatarı"]')).not.toBeNull();
  });
});
