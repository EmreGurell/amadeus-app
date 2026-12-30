// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", async (original) => ({ ...await original<object>(), apiJson: mocks.apiJson }));
import { brandTarget, fetchModelCatalog, targetChipLabel } from "@/components/app/model-picker";
import { modelNameOf, resetModelNames } from "@/lib/model-names";

const label = (brand: string, model: string) => targetChipLabel(brandTarget(brand, { accountId: "a1", model }), [], []);
beforeEach(() => { localStorage.clear(); resetModelNames(); });
afterEach(() => { vi.useRealTimers(); });

it("keeps a model's name after its list is out of date and after a restart", async () => {
  vi.useFakeTimers();
  mocks.apiJson.mockResolvedValue({ account_id: "a1", models: [{ id: "claude-ozel", label: "Claude Özel" }] });
  expect(label("claude", "claude-ozel")).toBe("claude-ozel");
  await fetchModelCatalog("claude", "a1");
  expect(label("claude", "claude-ozel")).toBe("Claude Özel");
  vi.advanceTimersByTime(6 * 60_000);
  expect(label("claude", "claude-ozel")).toBe("Claude Özel");
  resetModelNames(); // as after a restart: only what is stored is left
  expect(label("claude", "claude-ozel")).toBe("Claude Özel");
});

it("reads a name from an id no list has named yet, and leaves others as they are", () => {
  expect(label("claude", "claude-opus-5-6")).toBe("Claude Opus 5.6");
  expect(modelNameOf("codex", "gpt-6.1-sol")).toBe("GPT-6.1 Sol");
  expect(modelNameOf("ollama", "qwen3:8b")).toBe("qwen3:8b");
  localStorage.setItem("amadeus.modelNames", "{bozuk"); resetModelNames();
  expect(modelNameOf("claude", "claude-sonnet-5-5")).toBe("Claude Sonnet 5.5");
});
