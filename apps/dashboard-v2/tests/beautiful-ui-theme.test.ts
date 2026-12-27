import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

const css = readFileSync(path.resolve(path.dirname(fileURLToPath(import.meta.url)),
  "../src/components/beautiful-ui/beautiful-ui.css"), "utf8");

function block(selector: string): Record<string, string> {
  const start = css.indexOf(`${selector} {`);
  expect(start).toBeGreaterThanOrEqual(0);
  const body = css.slice(css.indexOf("{", start) + 1, css.indexOf("\n}", start));
  const tokens: Record<string, string> = {};
  for (const match of body.replace(/\/\*[\s\S]*?\*\//g, "").matchAll(/(--[\w-]+)\s*:\s*([^;]+);/g)) {
    tokens[match[1]!] = match[2]!.replace(/\s+/g, " ").trim();
  }
  return tokens;
}

describe("Beautiful UI theme", () => {
  const amadeus = block(".bui");
  const original = block('html[data-bui-theme="original"] .bui');

  it("binds every colour token of the default look to an app variable instead of a fixed value", () => {
    const colours = Object.entries(amadeus).filter(([name]) => !name.startsWith("--shadow"));
    expect(colours.length).toBeGreaterThan(20);
    for (const [name, value] of colours) expect(value, name).toMatch(/var\(--/);
    expect(amadeus["--ink"]).toBe("var(--foreground)");
    expect(amadeus["--ink-2"]).toBe("var(--muted-foreground)");
    expect(amadeus["--ink-3"]).toBe("var(--text-dim)");
    expect(amadeus["--green"]).toBe("var(--success)");
    expect(amadeus["--red"]).toBe("var(--error)");
    expect(amadeus["--orange"]).toBe("var(--warning)");
    // The accent palette (html[data-accent]) writes --tint.
    expect(amadeus["--accent"]).toBe("var(--tint)");
  });

  it("never reads a token under its own name, which would be a cycle", () => {
    for (const [name, value] of Object.entries(amadeus)) expect(value, name).not.toContain(`var(${name})`);
    expect(amadeus["--surface"]).toBe("var(--app-surface)");
    expect(css).toMatch(/:root\s*\{[^}]*--app-surface:\s*var\(--surface\)/);
  });

  it("leaves the app's type size and tracking alone by default and keeps the upstream ones for the original look", () => {
    const defaultBody = css.slice(css.indexOf(".bui {"), css.indexOf("\n}", css.indexOf(".bui {")));
    expect(defaultBody).not.toMatch(/font-size|letter-spacing/);
    const originalBody = css.slice(css.indexOf('html[data-bui-theme="original"] .bui {'));
    expect(originalBody.slice(0, originalBody.indexOf("\n}"))).toMatch(/font-size: 14px;[\s\S]*letter-spacing: -0\.01em/);
  });

  it("keeps the upstream values for the original look, token for token", () => {
    expect(Object.keys(original).sort()).toEqual(Object.keys(amadeus).sort());
    expect(original["--accent"]).toBe("oklch(0.68 0.173 253.301)");
    expect(original["--ink"]).toBe("oklch(0.964 0.002 247.839)");
  });

  it("fills the call-to-action button with the app's primary button colours by default and upstream's accent in the original look", () => {
    expect(amadeus["--action"]).toBe("var(--primary)");
    expect(amadeus["--action-ink"]).toBe("var(--primary-foreground)");
    expect(amadeus["--action-hover"]).toContain("var(--primary)");
    expect(original["--action"]).toBe("var(--accent)");
    expect(original["--action-ink"]).toBe("oklch(1 0 0)");
    expect(original["--action-hover"]).toBe("var(--accent-ink)");
    const button = readFileSync(path.resolve(path.dirname(fileURLToPath(import.meta.url)),
      "../src/components/beautiful-ui/button.tsx"), "utf8");
    // the variant reads the token; no theme condition in the component
    expect(button).toMatch(/accent: `bg-action text-action-ink hover:bg-action-hover/);
    expect(button).not.toMatch(/data-bui-theme|bg-accent/);
  });

  it("stills the Loading State grid and label under reduced motion, from the system or the app setting", () => {
    expect(css).toMatch(/@media \(prefers-reduced-motion: reduce\)\s*\{\s*\.bui \.bui-loader-cell\s*\{\s*animation: none !important;/);
    expect(css).toMatch(/html\[data-reduced-motion="true"\] \.bui \.bui-loader-cell\s*\{\s*animation: none !important;/);
    // The label is still by itself; only the highlight over it moves.
    expect(css).toMatch(/@media \(prefers-reduced-motion: reduce\)\s*\{[^@]*\.bui \.bui-loader-shine\s*\{\s*display: none;/);
    expect(css).toMatch(/html\[data-reduced-motion="true"\] \.bui \.bui-loader-shine\s*\{\s*display: none;/);
  });
});
