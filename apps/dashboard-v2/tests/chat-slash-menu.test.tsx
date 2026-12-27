import { act, type KeyboardEvent as ReactKeyboardEvent } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SlashMenu } from "@/components/app/slash-menu";
import { brandTarget, type ModelPickerCatalog } from "@/components/app/model-picker";
import { useChatSlashMenu } from "@/hooks/use-chat-slash-menu";
import type { ChatProject, DashboardSkill } from "@/lib/api";

const promptSkill = { id: "skill-plan", name: "planning", description: "Plan a clear next step", type: "prompt" } as DashboardSkill;
const mcpSkill = { id: "skill-tools", name: "tools", description: "Use connected tools", type: "mcp" } as DashboardSkill;
const project = { id: 17, name: "Research" } as ChatProject;
const catalog: ModelPickerCatalog = {
  providers: [], accounts: [], loaded: false, accountsLoaded: false,
  refresh: vi.fn(async () => undefined),
};

type MenuOptions = Parameters<typeof useChatSlashMenu>[0];
let root: Root | undefined;
let container: HTMLDivElement;
let menu: ReturnType<typeof useChatSlashMenu> | undefined;

function defaults(overrides: Partial<MenuOptions> = {}): MenuOptions {
  return {
    text: "/", enabled: true, readOnly: false, locked: false, target: brandTarget("claude"), catalog,
    skills: [promptSkill, mcpSkill], selectedSkillIds: [], chatProjects: [],
    onTextChange: vi.fn(), onTarget: vi.fn(), onSkillSelect: vi.fn(), onOpenModelPicker: vi.fn(),
    ...overrides,
  };
}

function MenuHarness({ options }: { options: MenuOptions }) {
  menu = useChatSlashMenu(options);
  return <>
    <textarea aria-label="Composer" aria-controls={menu.open ? "slash-menu-list" : undefined}
      aria-activedescendant={menu.activeDescendant} onKeyDown={menu.onKeyDown} />
    {menu.open && <SlashMenu groups={menu.groups} activeIndex={menu.activeIndex}
      onActiveChange={menu.onActiveChange} onChoose={menu.onChoose}
      submenuTitle={menu.submenuTitle} onBack={menu.back} />}
  </>;
}

function render(options: MenuOptions) {
  if (!root) {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  }
  act(() => root?.render(<MenuHarness options={options} />));
}

function chooseKey(key: string) {
  if (!menu) throw new Error("Slash menu is not mounted");
  const event = new window.KeyboardEvent("keydown", { key, bubbles: true, cancelable: true });
  act(() => menu?.onKeyDown(event as unknown as ReactKeyboardEvent<HTMLTextAreaElement>));
  return event;
}

function optionIds() {
  return menu?.groups.flatMap((group) => group.items.map((option) => option.id)) ?? [];
}

beforeEach(() => {
  menu = undefined;
  container = document.createElement("div");
  document.body.innerHTML = "";
});

afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  menu = undefined;
  document.body.innerHTML = "";
});

describe("slash composer menu", () => {
  it("renders an accessible listbox and filters prompt skills by name or description", () => {
    render(defaults({ text: "/plan" }));
    expect(menu?.open).toBe(true);
    expect(container.querySelector('[role="listbox"]')).not.toBeNull();
    expect(container.querySelector('[role="option"]')?.textContent).toContain("planning");
    expect(container.querySelector('[role="option"]')?.textContent).toContain("Plan a clear next step");
    expect(optionIds()).not.toContain("skill:skill-tools");
    expect(container.querySelector("textarea")?.getAttribute("aria-activedescendant")).toBe("slash-menu-option-0");
  });

  it("closes for invalid queries, read-only dictation, disabled routes, and empty matches", () => {
    for (const options of [
      defaults({ text: "/plan x" }), defaults({ text: "write /plan" }),
      defaults({ readOnly: true }), defaults({ enabled: false }), defaults({ text: "/does-not-match" }),
    ]) {
      render(options);
      expect(menu?.open).toBe(false);
    }
  });

  it("hides model, reasoning, and fast commands while locked and hides unsupported target actions", () => {
    render(defaults({ locked: true, text: "/" }));
    expect(optionIds()).not.toContain("model");
    expect(optionIds()).not.toContain("reasoning");
    expect(optionIds()).not.toContain("fast");

    render(defaults({ target: brandTarget("ollama"), text: "/" }));
    expect(optionIds()).toContain("model");
    expect(optionIds()).not.toContain("reasoning");
    expect(optionIds()).not.toContain("fast");
  });

  it("shows Projede çalış only when a project assignment path exists", () => {
    render(defaults({ text: "/" }));
    expect(optionIds()).not.toContain("project");

    render(defaults({ text: "/", chatProjects: [project], onProjectSelect: vi.fn() }));
    expect(optionIds()).toContain("project");
  });

  it("shows the current project's selected state and the remove-project action", () => {
    const options = defaults({ text: "/", chatProjects: [project], chatProjectId: project.id,
      onProjectSelect: vi.fn() });
    render(options);
    const projectCommand = menu!.groups.flatMap((group) => group.items).find((item) => item.id === "project");
    act(() => menu?.onChoose(projectCommand!));

    expect(optionIds()).toContain(`project:${project.id}`);
    expect(optionIds()).toContain("project:none");
    expect(menu?.groups[0].items.find((item) => item.id === `project:${project.id}`)?.description).toBe("Seçili");
  });

  it("wraps arrow selection, Enter and Tab select, and Escape closes without changing text", () => {
    render(defaults({ text: "/" }));
    const count = optionIds().length;
    chooseKey("ArrowUp");
    expect(menu?.activeIndex).toBe(count - 1);
    chooseKey("ArrowDown");
    expect(menu?.activeIndex).toBe(0);

    const skillOptions = defaults({ text: "/plan" });
    render(skillOptions);
    const enter = chooseKey("Enter");
    expect(enter.defaultPrevented).toBe(true);
    expect(skillOptions.onSkillSelect).toHaveBeenCalledWith(promptSkill);
    expect(skillOptions.onTextChange).toHaveBeenCalledWith("");

    const tabOptions = defaults({ text: "/plan" });
    render(tabOptions);
    const tab = chooseKey("Tab");
    expect(tab.defaultPrevented).toBe(true);
    expect(tabOptions.onSkillSelect).toHaveBeenCalledWith(promptSkill);

    const escapeOptions = defaults({ text: "/plan" });
    render(escapeOptions);
    const escape = chooseKey("Escape");
    expect(escape.defaultPrevented).toBe(true);
    expect(menu?.open).toBe(false);
    expect(escapeOptions.onTextChange).not.toHaveBeenCalled();
  });

  it("highlights hovered options and selects a skill by mouse click", () => {
    render(defaults({ text: "/" }));
    const fastIndex = optionIds().indexOf("fast");
    const fastOption = container.querySelector(`#slash-menu-option-${fastIndex}`);
    if (!fastOption) throw new Error("Fast option was not rendered");
    act(() => fastOption.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    expect(menu?.activeIndex).toBe(fastIndex);

    const options = defaults({ text: "/plan" });
    render(options);
    const skillOption = container.querySelector('[role="option"]');
    if (!skillOption) throw new Error("Skill option was not rendered");
    act(() => skillOption.dispatchEvent(new MouseEvent("click", { bubbles: true })));
    expect(options.onSkillSelect).toHaveBeenCalledWith(promptSkill);
    expect(options.onTextChange).toHaveBeenCalledWith("");
  });

  it("clears the slash query and invokes the existing model picker action", () => {
    const options = defaults({ text: "/model" });
    render(options);
    const model = menu!.groups.flatMap((group) => group.items).find((item) => item.id === "model");
    expect(model).toBeDefined();
    act(() => menu?.onChoose(model!));
    expect(options.onTextChange).toHaveBeenCalledWith("");
    expect(options.onOpenModelPicker).toHaveBeenCalledOnce();
  });

  it("opens reasoning and project submenus and applies selected values", () => {
    const targetChange = vi.fn();
    const options = defaults({ target: brandTarget("claude"), onTarget: targetChange,
      chatProjects: [project], onProjectSelect: vi.fn() });
    render(options);
    const reasoning = menu!.groups.flatMap((group) => group.items).find((item) => item.id === "reasoning");
    act(() => menu?.onChoose(reasoning!));
    expect(menu?.groups[0].items.map((item) => item.id)).toContain("effort:high");
    const high = menu!.groups[0].items.find((item) => item.id === "effort:high");
    act(() => menu?.onChoose(high!));
    expect(targetChange).toHaveBeenCalledWith(expect.objectContaining({ brand: "claude", effort: "high" }));

    render(options);
    const projectCommand = menu!.groups.flatMap((group) => group.items).find((item) => item.id === "project");
    act(() => menu?.onChoose(projectCommand!));
    const projectChoice = menu!.groups[0].items.find((item) => item.id === "project:17");
    act(() => menu?.onChoose(projectChoice!));
    expect(options.onProjectSelect).toHaveBeenCalledWith(17);
  });

  it("toggles fast mode only for a supporting brand", () => {
    const onTarget = vi.fn();
    const options = defaults({ text: "/hızlı", onTarget });
    render(options);
    const fast = menu!.groups.flatMap((group) => group.items).find((item) => item.id === "fast");
    expect(fast?.description).toContain("1,5 kat hız, daha fazla kullanım");
    act(() => menu?.onChoose(fast!));
    expect(onTarget).toHaveBeenCalledWith(expect.objectContaining({ brand: "claude", fast: true }));
  });
});

it("opens approval selection in a locked conversation", () => {
  const onOpenApprovalPicker = vi.fn();
  render(defaults({ locked: true, onOpenApprovalPicker }));
  expect(optionIds()).toContain("approval");
  const option = menu!.groups.flatMap((group) => group.items).find((item) => item.id === "approval")!;
  act(() => menu!.onChoose(option));
  expect(onOpenApprovalPicker).toHaveBeenCalledOnce();
});
// H5.1f: the command is the permission preset now; its old name still finds it.
it.each(["/izin", "/hazır", "/onay", "/plan"])("finds the permission preset command by %s and opens the picker", (text) => {
  const onOpenApprovalPicker = vi.fn();
  render(defaults({ text, skills: [], onOpenApprovalPicker }));
  expect(optionIds()).toContain("approval");
  const option = menu!.groups.flatMap((group) => group.items).find((item) => item.id === "approval")!;
  expect(option.label).toBe("İzin hazır ayarı");
  act(() => menu!.onChoose(option));
  expect(onOpenApprovalPicker).toHaveBeenCalledOnce();
});
it("omits approval selection for composers that do not expose it", () => {
  render(defaults());
  expect(optionIds()).not.toContain("approval");
});
