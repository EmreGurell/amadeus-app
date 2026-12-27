import { act } from "react";
import { createRoot } from "react-dom/client";
import { ProjectRecipeExport, ProjectRecipeImport } from "@/components/app/project-recipe";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson }));
let host: HTMLDivElement;
let root: ReturnType<typeof createRoot>;

beforeEach(() => { host = document.createElement("div"); document.body.appendChild(host); root = createRoot(host); globalThis.IS_REACT_ACT_ENVIRONMENT = true; mocks.apiJson.mockReset(); });
afterEach(() => { act(() => root.unmount()); host.remove(); });
const install = () => Array.from(host.querySelectorAll("button")).find((button) => button.textContent === "Tariften kur")!;
const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

it("keeps URL and instructions out of export until selected", async () => {
  mocks.apiJson.mockResolvedValue({ version: 1, name: "Example" });
  act(() => root.render(<ProjectRecipeExport repoId={4} open onOpenChange={() => {}} />));
  await settle();
  expect(mocks.apiJson).toHaveBeenCalledWith("backend", "GET", "/projects/4/recipe?include_url=false&include_instructions=false");
  const checks = document.querySelectorAll<HTMLInputElement>('input[type="checkbox"]');
  expect(checks).toHaveLength(2);
  act(() => checks[1].click());
  await settle();
  expect(mocks.apiJson).toHaveBeenLastCalledWith("backend", "GET", "/projects/4/recipe?include_url=false&include_instructions=true");
});

it("imports the recipe only with a valid selected local folder", async () => {
  const created = vi.fn();
  const chat = { id: 1, name: "Example" };
  mocks.apiJson.mockResolvedValue({ chat });
  act(() => root.render(<ProjectRecipeImport repoPath="/local/repo" validRepoPath={false} onCreated={created} />));
  const textarea = host.querySelector("textarea")!;
  act(() => { Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(textarea, '{"version":1,"name":"Example"}'); textarea.dispatchEvent(new Event("input", { bubbles: true })); });
  expect(install().disabled).toBe(true);
  act(() => root.render(<ProjectRecipeImport repoPath="/local/repo" validRepoPath onCreated={created} />));
  act(() => install().click());
  await settle();
  expect(mocks.apiJson).toHaveBeenCalledWith("backend", "POST", "/projects/recipe/import", { recipe: { version: 1, name: "Example" }, repo_path: "/local/repo", vault_note: "Example" });
  expect(created).toHaveBeenCalledWith(chat);
});
