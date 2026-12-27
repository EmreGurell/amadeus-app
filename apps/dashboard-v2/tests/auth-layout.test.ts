import { readFileSync } from "node:fs";

const css = readFileSync("src/components/app/auth-screen.css", "utf8");
function stylesheet() {
  const sheet = new CSSStyleSheet();
  // jsdom does not implement viewport layout; inspect the parsed media rules.
  const style = document.createElement("style"); style.textContent = css; document.head.append(style);
  return { sheet: style.sheet ?? sheet, dispose: () => style.remove() };
}
it("scopes the cool auth palette and centers one 360px column", () => {
  const { sheet, dispose } = stylesheet();
  try {
    const rules = Array.from(sheet.cssRules).filter((r): r is CSSStyleRule => r instanceof CSSStyleRule);
    const palette = rules.find((r) => r.selectorText === ".auth-root, .auth-popover")!;
    expect(palette.style.getPropertyValue("--auth-bg")).toBe("#101114");
    expect(palette.style.getPropertyValue("--auth-field")).toBe("#181a1e");
    expect(rules.some((r) => r.selectorText === ":root" || r.selectorText === "body")).toBe(false);
    expect(rules.find((r) => r.selectorText === ".auth-panel")?.style.getPropertyValue("width")).toBe("100%");
    expect(rules.find((r) => r.selectorText === ".auth-stack")?.style.getPropertyValue("width")).toBe("360px");
  } finally { dispose(); }
});
