import { describe, expect, it } from "vitest";
import { projectRunInput, projectRunKey, validRunCommand } from "@/lib/project-run";

describe("project command boundary", () => {
  it("keys configuration by local target and repository identity without names or paths", () => {
    expect(projectRunKey(42)).toBe("amadeus.v2.projectRun:local:42");
    expect(() => projectRunKey(42, "remote")).toThrow();
    expect(() => projectRunKey(-1)).toThrow();
  });
  it("quotes shell metacharacters as one login-shell argument", () => {
    expect(projectRunInput("printf '%s' \"a; $(printf b)\" && npm run dev")).toBe(
      "exec /bin/zsh -lc 'printf '\\''%s'\\'' \"a; $(printf b)\" && npm run dev'\r");
  });
  it("rejects terminal control input and multiline commands", () => {
    for (const command of ["", "  ", "npm run dev\nexit", "npm run dev\r", "dev\u001b[2J", "x".repeat(8001)]) {
      expect(validRunCommand(command)).toBe(false);
      expect(() => projectRunInput(command)).toThrow();
    }
    expect(validRunCommand("npm run dev -- --port 4100")).toBe(true);
  });
});
