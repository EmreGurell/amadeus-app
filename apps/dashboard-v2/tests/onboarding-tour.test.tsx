import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { OnboardingTour } from "@/components/app/onboarding-tour";
import { offerTour, openTour, tourIsDue } from "@/lib/onboarding";

vi.mock("@/components/app/bot-character-view", () => ({ BotCharacterView: () => null }));

let host: HTMLDivElement, root: Root;
const onOpen = vi.fn();
const tour = () => document.body.querySelector<HTMLElement>("[data-tour]");
const click = (label: string) => act(async () => [...tour()!.querySelectorAll("button")].find((one) => one.textContent === label)!.click());
const render = (notes = true) => act(async () => root.render(<OnboardingTour notes={notes} onOpen={onOpen} />));

beforeEach(() => { localStorage.clear(); onOpen.mockReset(); host = document.body.appendChild(document.createElement("div")); root = createRoot(host); });
afterEach(async () => { await act(async () => root.unmount()); host.remove(); });

describe("the welcome tour", () => {
  it("does not open on its own unless the main window offered it", async () => {
    await render();
    expect(tour()).toBeNull();
  });

  it("opens once on the main window and not after it was skipped", async () => {
    offerTour();
    await render();
    expect(tour()?.textContent).toContain("Amadeus'a hoş geldin");
    await click("Atla");
    expect(tour()).toBeNull();
    offerTour();
    expect(tourIsDue()).toBe(false);
  });

  it("walks through every step, back too, and ends with Başla", async () => {
    await render();
    await act(async () => openTour());
    await click("Devam"); await click("Geri");
    expect(tour()?.textContent).toContain("1 / 7");
    expect(document.activeElement?.textContent).toBe("Amadeus'a hoş geldin");
    for (let step = 1; step < 7; step++) await click("Devam");
    expect(tour()?.textContent).toContain("Botlarına yeni şeyler öğret");
    await click("Başla");
    expect(tour()).toBeNull();
  });

  it("opens the page a step is about, and offers Notes only where there are notes", async () => {
    await render(false);
    await act(async () => openTour());
    for (let step = 1; step < 5; step++) await click("Devam");
    expect(tour()?.textContent).toContain("Notlar senin");
    expect(tour()?.textContent).not.toContain("Notları aç");
    await click("Devam"); await click("Otomasyonları aç");
    expect(onOpen).toHaveBeenCalledWith({ page: "automations" });
    expect(tour()).toBeNull();
  });
});
