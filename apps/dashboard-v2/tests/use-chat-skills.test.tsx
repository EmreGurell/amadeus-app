import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { brandTarget, type ModelPickerCatalog } from "@/components/app/model-picker";
import { useChatSlashMenu } from "@/hooks/use-chat-slash-menu";
import { resetChatSkillsCacheForTests, useChatSkills } from "@/hooks/use-chat-skills";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: mocks.apiJson };
});

const catalog: ModelPickerCatalog = {
  providers: [], accounts: [], loaded: false, accountsLoaded: false,
  refresh: vi.fn(async () => undefined),
};
let root: Root | undefined;
let container: HTMLDivElement;
let skillsState: ReturnType<typeof useChatSkills> | undefined;
let menuState: ReturnType<typeof useChatSlashMenu> | undefined;

function SkillsAndMenu({ text = "/" }: { text?: string }) {
  skillsState = useChatSkills();
  menuState = useChatSlashMenu({
    text, enabled: true, readOnly: false, locked: false, target: brandTarget("claude"), catalog,
    skills: skillsState.skills, selectedSkillIds: [], chatProjects: [],
    onTextChange: vi.fn(), onTarget: vi.fn(), onSkillSelect: vi.fn(), onNewChat: vi.fn(),
    onOpenModelPicker: vi.fn(), refreshSkillsIfStale: skillsState.refreshIfStale,
  });
  return <div data-testid="menu-options">{menuState.groups.flatMap((group) => group.items)
    .map((option) => <span key={option.id}>{option.id}</span>)}</div>;
}

function mount(element: ReactNode) {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(element));
}

async function settle() {
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
}

beforeEach(() => {
  resetChatSkillsCacheForTests();
  mocks.apiJson.mockReset();
});

afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  skillsState = undefined;
  menuState = undefined;
  document.body.innerHTML = "";
  vi.restoreAllMocks();
});

it("keeps commands available and hides the skill section when loading fails", async () => {
  mocks.apiJson.mockReset().mockRejectedValue(new Error("skills unavailable"));
  mount(<SkillsAndMenu />);
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

  expect(skillsState?.status).toBe("error");
  expect(menuState?.open).toBe(true);
  expect(container.textContent).toContain("model");
  expect(container.textContent).not.toContain("skill:");
  expect(container.querySelector('[role="alert"]')).toBeNull();
  expect(mocks.apiJson).toHaveBeenCalledOnce();
  expect(mocks.apiJson).toHaveBeenCalledWith("backend", "GET", "/skills");
});

it("shows cached skills immediately on mount and replaces them after revalidation", async () => {
  const oldSkill = { id: "old", name: "old-skill", description: "", type: "prompt" };
  const newSkill = { id: "new", name: "new-skill", description: "", type: "prompt" };
  mocks.apiJson.mockResolvedValueOnce([oldSkill]).mockResolvedValueOnce([newSkill]);
  mount(<SkillsAndMenu text="draft" />);
  await settle();
  expect(skillsState?.skills).toEqual([oldSkill]);

  await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
  mount(<SkillsAndMenu text="draft" />);
  expect(skillsState?.skills).toEqual([oldSkill]);
  await settle();

  expect(skillsState?.skills).toEqual([newSkill]);
  expect(mocks.apiJson).toHaveBeenCalledTimes(2);
});

it("refreshes a stale catalog when a slash query has no current matches", async () => {
  const oldSkill = { id: "old", name: "old-skill", description: "", type: "prompt" };
  const addedSkill = { id: "added", name: "added-skill", description: "", type: "prompt" };
  const now = vi.spyOn(Date, "now").mockReturnValue(1_000);
  mocks.apiJson.mockResolvedValueOnce([oldSkill])
    .mockRejectedValueOnce(new Error("refresh unavailable"))
    .mockResolvedValueOnce([oldSkill, addedSkill]);

  mount(<SkillsAndMenu text="draft" />);
  await settle();
  await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";

  now.mockReturnValue(2_000);
  mount(<SkillsAndMenu text="draft" />);
  expect(skillsState?.skills).toEqual([oldSkill]);
  await settle();
  expect(skillsState?.status).toBe("ready");
  expect(container.querySelector('[role="alert"]')).toBeNull();
  expect(skillsState?.skills).toEqual([oldSkill]);

  now.mockReturnValue(32_001);
  await act(async () => root?.render(<SkillsAndMenu text="/added-skill" />));
  await settle();
  expect(skillsState?.skills).toEqual([oldSkill, addedSkill]);
  expect(menuState?.open).toBe(true);
  expect(container.textContent).toContain("skill:added");
  expect(mocks.apiJson).toHaveBeenCalledTimes(3);
});
