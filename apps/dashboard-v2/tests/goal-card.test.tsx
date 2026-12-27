// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { GoalCard } from "@/components/app/goal-card";
import type { ChatGoalControls } from "@/hooks/use-chat-goal";
import type { ChatGoal } from "@/lib/chat-goal";

let root: Root;
let container: HTMLDivElement;

const goal = (extra: Partial<ChatGoal> = {}): ChatGoal => ({
  id: "goal_1", objective: "Göçü bitir ve tüm testleri geçir", successCriteria: ["testler geçiyor", "vet temiz"],
  status: "active", turnsUsed: 3, maxTurns: 20, tokensUsed: 12400, tokenBudget: 50000, lastNote: "", lastEvidence: [],
  closedReason: "", elapsedSeconds: 125, ...extra,
});
const controls = (extra: Partial<ChatGoalControls> = {}): ChatGoalControls => ({
  goal: goal(), limits: { defaultMaxTurns: 20, maxTurnsCeiling: 50, tokenBudgetCeiling: null }, continuing: true,
  visible: true, busy: false, error: null,
  pause: vi.fn(async () => true), resume: vi.fn(async () => true), clear: vi.fn(async () => true),
  raise: vi.fn(async () => true), dismiss: vi.fn(), ...extra,
});
async function render(value: ChatGoalControls) { await act(async () => root.render(<GoalCard goal={value} />)); return value; }
const card = () => container.querySelector<HTMLElement>('section[aria-label="Hedef"]');
const button = (label: string) => container.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`);
const actionLabels = () => [...container.querySelectorAll<HTMLButtonElement>("[data-goal-actions] button")]
  .map((element) => element.getAttribute("aria-label"));
const click = async (element: HTMLElement | null) => { await act(async () => { element!.click(); }); };
const type = async (input: HTMLInputElement, value: string) => {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
};

beforeEach(() => {
  container = document.createElement("div"); document.body.appendChild(container);
  root = createRoot(container); globalThis.IS_REACT_ACT_ENVIRONMENT = true;
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

it("shows nothing when the chat has no goal card", async () => {
  await render(controls({ goal: null, visible: false }));
  expect(card()).toBeNull();
  await render(controls({ goal: goal({ status: "complete" }), visible: false }));
  expect(card()).toBeNull();
});

it("shows the objective on one line, the status in words, and the budget", async () => {
  await render(controls());
  const toggle = button("Hedef ayrıntıları")!;
  expect(toggle.textContent).toContain("Göçü bitir ve tüm testleri geçir");
  expect(toggle.querySelector(".truncate")).not.toBeNull();
  expect(container.querySelector("[data-goal-status]")?.textContent).toBe("Sürüyor");
  expect(card()!.textContent).toContain("Tur 3/20");
  expect(card()!.textContent).toContain("12,4 bin / 50 bin token");
  const bar = container.querySelector('[role="progressbar"]')!;
  expect(bar.getAttribute("aria-valuenow")).toBe("25");
  expect(bar.getAttribute("aria-label")).toBe("Hedef bütçesi");
});

it.each([
  ["active", true, "Sürüyor", ["Hedefi duraklat", "Hedef bütçesini artır", "Hedefi temizle"]],
  ["active", false, "Bekliyor", ["Hedefi duraklat", "Hedef bütçesini artır", "Hedefi temizle"]],
  ["paused", false, "Duraklatıldı", ["Hedefi sürdür", "Hedef bütçesini artır", "Hedefi temizle"]],
  ["blocked", false, "Engellendi", ["Hedefi duraklat", "Hedefi sürdür", "Hedef bütçesini artır", "Hedefi temizle"]],
  ["budget_limited", false, "Bütçe doldu", ["Hedef bütçesini artır", "Hedefi temizle"]],
  ["usage_limited", false, "Kullanım limiti", ["Hedefi sürdür", "Hedef bütçesini artır", "Hedefi temizle"]],
  ["complete", false, "Tamamlandı", ["Hedef kartını kapat"]],
])("%s (continuing %s): %s and its buttons", async (status, continuing, label, actions) => {
  await render(controls({ goal: goal({ status }), continuing }));
  expect(container.querySelector("[data-goal-status]")?.textContent).toBe(label);
  expect(actionLabels()).toEqual(actions);
});

it("shows the note of a paused or blocked goal under its status", async () => {
  await render(controls({ goal: goal({ status: "blocked", lastNote: "ilerleme yok: art arda 3 otomatik turda ne araç çağrısı ne metin" }) }));
  expect(container.querySelector("[data-goal-note]")?.textContent).toContain("ilerleme yok");
  await render(controls({ goal: goal({ status: "active", lastNote: "eski not" }) }));
  expect(container.querySelector("[data-goal-note]")).toBeNull();
});

it("points aria-controls at the details only while they are there", async () => {
  await render(controls());
  const toggle = button("Hedef ayrıntıları")!;
  expect(toggle.hasAttribute("aria-controls")).toBe(false);
  await click(toggle);
  const id = toggle.getAttribute("aria-controls");
  expect(id).toBeTruthy();
  expect(document.getElementById(id!)).not.toBeNull();
  await click(toggle);
  expect(toggle.hasAttribute("aria-controls")).toBe(false);
});

it("opens by keyboard to the full objective, its criteria and its evidence, and closes with Escape", async () => {
  await render(controls({ goal: goal({ status: "complete", lastEvidence: ["go test ./... geçti", "go vet temiz"], lastNote: "bitti" }) }));
  const toggle = button("Hedef ayrıntıları")!;
  expect(toggle.getAttribute("aria-expanded")).toBe("false");
  await click(toggle);
  expect(toggle.getAttribute("aria-expanded")).toBe("true");
  const details = document.getElementById(toggle.getAttribute("aria-controls")!)!;
  expect(details.textContent).toContain("Göçü bitir ve tüm testleri geçir");
  expect([...details.querySelectorAll("[data-goal-criteria] li")].map((li) => li.textContent)).toEqual(["testler geçiyor", "vet temiz"]);
  expect([...details.querySelectorAll("[data-goal-evidence] li")].map((li) => li.textContent)).toEqual(["go test ./... geçti", "go vet temiz"]);
  expect(details.textContent).toContain("bitti");
  await act(async () => { toggle.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
  expect(toggle.getAttribute("aria-expanded")).toBe("false");
});

it("pauses and resumes through the hook", async () => {
  const value = await render(controls());
  await click(button("Hedefi duraklat"));
  expect(value.pause).toHaveBeenCalledTimes(1);
  const paused = await render(controls({ goal: goal({ status: "paused" }), continuing: false }));
  await click(button("Hedefi sürdür"));
  expect(paused.resume).toHaveBeenCalledTimes(1);
});

it("asks before it clears", async () => {
  const value = await render(controls());
  await click(button("Hedefi temizle"));
  expect(value.clear).not.toHaveBeenCalled();
  const confirm = container.querySelector<HTMLElement>('[role="group"][aria-label="Hedefi temizleme onayı"]')!;
  expect(confirm.textContent).toContain("Hedef temizlensin mi?");
  expect(document.activeElement?.textContent).toBe("Vazgeç");
  await click([...confirm.querySelectorAll("button")].find((element) => element.textContent === "Vazgeç")!);
  expect(container.querySelector('[aria-label="Hedefi temizleme onayı"]')).toBeNull();
  expect(value.clear).not.toHaveBeenCalled();
  await click(button("Hedefi temizle"));
  const again = container.querySelector<HTMLElement>('[aria-label="Hedefi temizleme onayı"]')!;
  await click([...again.querySelectorAll("button")].find((element) => element.textContent === "Temizle")!);
  expect(value.clear).toHaveBeenCalledTimes(1);
});

it("raises the budget from a small form, within the ceiling, and closes it once the gateway took it", async () => {
  const value = await render(controls({ goal: goal({ status: "budget_limited", turnsUsed: 20, maxTurns: 20 }), continuing: false,
    limits: { defaultMaxTurns: 20, maxTurnsCeiling: 50, tokenBudgetCeiling: 200000 } }));
  const toggle = button("Hedef bütçesini artır")!;
  await click(toggle);
  expect(toggle.getAttribute("aria-expanded")).toBe("true");
  const form = container.querySelector<HTMLFormElement>('form[aria-label="Hedef bütçesi"]')!;
  expect(form.textContent).toContain("Tavan: 50 tur");
  expect(form.textContent).toContain("200 bin token");
  const turns = form.querySelector<HTMLInputElement>('input[name="max_turns"]')!;
  const tokens = form.querySelector<HTMLInputElement>('input[name="token_budget"]')!;
  expect(turns.value).toBe("20");
  expect(tokens.value).toBe("50000");
  const submit = form.querySelector<HTMLButtonElement>('button[type="submit"]')!;
  expect(submit.disabled).toBe(true);
  await type(turns, "60");
  expect(form.querySelector('[role="alert"]')?.textContent).toBe("Tur sınırı en çok 50 olabilir.");
  expect(submit.disabled).toBe(true);
  await type(turns, "30");
  expect(form.querySelector('[role="alert"]')).toBeNull();
  await act(async () => { form.requestSubmit(); });
  expect(value.raise).toHaveBeenCalledWith({ maxTurns: 30 });
  expect(container.querySelector('form[aria-label="Hedef bütçesi"]')).toBeNull();
});

it("sends only what changed, and keeps the form open when the gateway refused", async () => {
  const value = await render(controls({ raise: vi.fn(async () => false) }));
  await click(button("Hedef bütçesini artır"));
  const form = container.querySelector<HTMLFormElement>('form[aria-label="Hedef bütçesi"]')!;
  await type(form.querySelector<HTMLInputElement>('input[name="token_budget"]')!, "80000");
  await act(async () => { form.requestSubmit(); });
  expect(value.raise).toHaveBeenCalledWith({ tokenBudget: 80000 });
  expect(container.querySelector('form[aria-label="Hedef bütçesi"]')).not.toBeNull();
});

it("offers a token budget to a goal with none, and does not take away a budget", async () => {
  await render(controls({ goal: goal({ tokenBudget: null }) }));
  await click(button("Hedef bütçesini artır"));
  const tokens = container.querySelector<HTMLInputElement>('input[name="token_budget"]')!;
  expect(tokens.value).toBe("");
  expect(tokens.placeholder).toBe("yok");
});

it("shows the endpoint's error on the card and turns the buttons off while a call is out", async () => {
  await render(controls({ error: "önce bütçeyi artır", busy: true }));
  expect(card()!.querySelector('[role="alert"]')?.textContent).toBe("önce bütçeyi artır");
  expect(actionLabels().every((label) => button(label!)!.disabled)).toBe(true);
});

it("closes a finished goal's card", async () => {
  const value = await render(controls({ goal: goal({ status: "complete" }) }));
  await click(button("Hedef kartını kapat"));
  expect(value.dismiss).toHaveBeenCalledTimes(1);
});
