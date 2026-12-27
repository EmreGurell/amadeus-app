import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ModelNameInput } from "@/components/app/model-name-input";
import type { ModelCatalogEntry } from "@/lib/api";

let root: Root, host: HTMLDivElement, value: string;
const many: ModelCatalogEntry[] = Array.from({ length: 354 }, (_, index) => ({ id: `vendor-${index % 7}/model-${index}`, label: `Model ${index}`, fast_supported: false }));

function Harness({ models, initial, state = "ready", onRetry }: { models: ModelCatalogEntry[]; initial: string; state?: "ready" | "error" | "loading"; onRetry?: () => void }) {
  const [current, setCurrent] = useState(initial);
  value = current;
  return <ModelNameInput className="" label="Model" models={models} onChange={setCurrent} onRetry={onRetry} state={state} value={current} />;
}
const input = () => host.querySelector("input")!;
const options = () => Array.from(host.querySelectorAll<HTMLElement>("[role=option]"));
async function render(props: Parameters<typeof Harness>[0]) { await act(async () => root.render(<Harness {...props} />)); }
async function focus() { await act(async () => input().focus()); }
async function type(text: string) {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input(), text);
    input().dispatchEvent(new Event("input", { bubbles: true }));
  });
}
async function press(key: string) { await act(async () => { input().dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true })); }); }

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

it("stays small with a list of hundreds and finds any of them by name or id", async () => {
  await render({ models: many, initial: "" });
  expect(options()).toHaveLength(0);
  await focus();
  expect(options()).toHaveLength(50);
  expect(host.textContent).toContain("304 model daha var");
  await type("MODEL-353");
  expect(options().map((option) => option.textContent)).toEqual(["Model 353vendor-3/model-353"]);
  await act(async () => options()[0].click());
  expect(value).toBe("vendor-3/model-353");
  expect(options()).toHaveLength(0);
});

it("opens on the whole list over a value that is already there", async () => {
  await render({ models: many, initial: "vendor-3/model-353" });
  await focus();
  expect(options()).toHaveLength(50);
});

it("takes what is written when the list does not have it", async () => {
  await render({ models: many, initial: "" });
  await focus();
  await type("baska/model:etiket");
  expect(options()).toHaveLength(0);
  expect(value).toBe("baska/model:etiket");
});

it("works from the keyboard", async () => {
  await render({ models: many.slice(0, 3), initial: "" });
  await focus();
  await press("ArrowDown"); await press("ArrowDown"); await press("Enter");
  expect(value).toBe("vendor-1/model-1");
  await press("ArrowDown");
  expect(options()).toHaveLength(3);
  await press("Escape");
  expect(options()).toHaveLength(0);
  expect(value).toBe("vendor-1/model-1");
});

it("says why there is no list and still takes a name", async () => {
  const onRetry = vi.fn();
  await render({ models: [], initial: "", state: "error", onRetry });
  expect(host.querySelector("[role=alert]")!.textContent).toContain("Model listesi alınamadı. Model adını elle yazabilirsin.");
  await act(async () => host.querySelector("button")!.click());
  expect(onRetry).toHaveBeenCalledOnce();
  await type("m"); expect(value).toBe("m");
  await render({ models: [], initial: "", state: "ready" });
  expect(host.textContent).toContain("Sağlayıcı model listelemedi");
});
