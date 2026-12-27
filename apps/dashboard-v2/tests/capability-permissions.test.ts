import { readFileSync, readdirSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const projectRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const mainSourceRoot = path.join(projectRoot, "src");
const quickChatSourcePaths = [
  "components/app/quick-chat-window.tsx",
  "components/app/model-picker.tsx",
  "components/app/agent-avatar.tsx",
  "components/app/dictation-footer.tsx",
  "components/app/chat-screen.tsx",
  "components/app/settings-accounts.tsx",
  "components/ai-elements/prompt-input.tsx",
  "components/ui/dropdown-menu.tsx",
  "hooks/use-dictation-composer-guard.ts",
  "hooks/use-dictation.ts",
  "hooks/use-gateway-agents.ts",
  "hooks/use-voice-dictation-support.ts",
];

function invokedCommands(source: string): string[] {
  return [...source.matchAll(/invoke(?:<[^>]+>)?\(\s*["']([a-z][a-z0-9_]*)["']/g)]
    .map((match) => match[1]);
}

function quickChatInvokedCommands(): string[] {
  const commands = quickChatSourcePaths.flatMap((filePath) => invokedCommands(
    readFileSync(path.join(mainSourceRoot, filePath), "utf8"),
  ));
  const apiSource = readFileSync(path.join(mainSourceRoot, "lib/api.ts"), "utf8");
  const apiJsonStart = apiSource.indexOf("export async function apiJson");
  const apiJsonEnd = apiSource.indexOf("\nexport function apiJsonCancellable", apiJsonStart);

  expect(apiJsonStart).toBeGreaterThanOrEqual(0);
  expect(apiJsonEnd).toBeGreaterThan(apiJsonStart);
  return [...commands, ...invokedCommands(apiSource.slice(apiJsonStart, apiJsonEnd))];
}

function mainWindowSources(directory: string): string[] {
  return readdirSync(directory, { withFileTypes: true }).flatMap((entry) => {
    const filePath = path.join(directory, entry.name);
    if (entry.isDirectory()) return mainWindowSources(filePath);
    if (!/\.[jt]sx?$/.test(entry.name) || filePath.endsWith("/components/app/quick-chat-window.tsx")) return [];
    return [filePath];
  });
}

describe("main window Quick Chat capabilities", () => {
  it("grants every quick_chat_* command invoked by main window source", () => {
    const commands = mainWindowSources(mainSourceRoot).flatMap((filePath) => {
      const source = readFileSync(filePath, "utf8");
      return [...source.matchAll(/invoke(?:<[^>]+>)?\(\s*["'](quick_chat_[a-z_]+)["']/g)]
        .map((match) => match[1]);
    });
    const capability = JSON.parse(readFileSync(
      path.join(projectRoot, "src-tauri/capabilities/default.json"), "utf8",
    )) as { permissions: string[] };
    const allowed = new Set(capability.permissions);
    const missing = [...new Set(commands)]
      .map((command) => `allow-${command.replaceAll("_", "-")}`)
      .filter((permission) => !allowed.has(permission));

    expect(commands.length).toBeGreaterThan(0);
    expect(missing).toEqual([]);
  });
});

describe("Quick Chat window capabilities", () => {
  it("grants every command invoked by the rendered component and hook tree", () => {
    const commands = quickChatInvokedCommands();
    const capability = JSON.parse(readFileSync(
      path.join(projectRoot, "src-tauri/capabilities/quick-chat.json"), "utf8",
    )) as { permissions: string[] };
    const allowed = new Set(capability.permissions);
    const missing = [...new Set(commands)]
      .map((command) => `allow-${command.replaceAll("_", "-")}`)
      .filter((permission) => !allowed.has(permission));

    expect(commands).toContain("agent_avatar");
    expect(commands).toContain("api_request");
    expect(commands.length).toBeGreaterThan(0);
    expect(missing).toEqual([]);
  });
});
