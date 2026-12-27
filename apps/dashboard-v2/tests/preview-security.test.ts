import { readFileSync, readdirSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

const tauriRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../src-tauri");
const read = (name: string) => readFileSync(path.join(tauriRoot, name), "utf8");
describe("preview capability boundary", () => {
  it("grants preview windows nothing, including local pages after redirects", () => {
    const capability = JSON.parse(read("capabilities/preview.json"));
    expect(capability.windows).toEqual(["preview-*"]);
    expect(capability.permissions).toEqual([]);
    expect(capability.local).toBe(false);
    for (const name of readdirSync(path.join(tauriRoot, "capabilities"))) {
      if (name === "preview.json" || !name.endsWith(".json")) continue;
      const other = JSON.parse(read(`capabilities/${name}`));
      expect((other.windows ?? []).every((label: string) => !new RegExp(`^${label.replaceAll("*", ".*")}$`).test("preview-1"))).toBe(true);
      expect((other.webviews ?? []).some((label: string) => new RegExp(`^${label.replaceAll("*", ".*")}$`).test("preview-1"))).toBe(false);
    }
    expect(JSON.parse(read("capabilities/default.json")).permissions).toContain("allow-preview-open");
    expect(read("build.rs")).toContain('"preview_open"');
    expect(read("src/lib.rs")).toContain("preview::preview_open");
  }, 3000);

  it("grants native browser control only to main and removes obsolete preflight", () => {
    for (const name of readdirSync(path.join(tauriRoot, "capabilities"))) {
      if (!name.endsWith(".json")) continue;
      const capability = JSON.parse(read(`capabilities/${name}`));
      expect(capability.permissions.includes("allow-preview-browser")).toBe(name === "default.json");
      if (name === "default.json") {
        expect(capability.windows ?? []).toEqual([]);
        expect(capability.webviews).toEqual(["main"]);
      }
    }
    expect(read("build.rs")).toContain('"preview_browser"');
    expect(read("src/lib.rs")).toContain("browser::preview_browser");
  }, 3000);

  it("keeps probe popup tracking isolated from the application menu and uses native runloop modes", () => {
    const probe = read("src/browser_spike.rs").split("pub fn prepare_probe_menu(")[1].split("#[cfg(test)]")[0];
    expect(probe).not.toMatch(/set_as_app_menu|remove_menu|sharedApplication|mainMenu/);
    // System mode values differ from their constant names. Literal names do
    // not register the cancellation timer with Cocoa's actual common modes.
    expect(probe).not.toMatch(/NSString::from_str/);
    expect(probe).toContain("use objc2_foundation::{NSArray, NSRunLoopCommonModes, NSDefaultRunLoopMode}");
    expect(probe).toContain("use objc2_app_kit::NSEventTrackingRunLoopMode");
    expect(probe).toContain("menu.inner_context().ns_menu()");
    expect(probe).toContain("sel!(cancelTrackingWithoutAnimation)");
  });

  it("keeps CSP null (an empty object blanks the packaged app) and removes iframe-only CSP", () => {
    const security = JSON.parse(read("tauri.conf.json")).app.security;
    expect(security.csp).toBeNull();
    expect(security.devCsp ?? security.csp).toEqual(security.csp);
    expect(security.dangerousDisableAssetCspModification).toEqual(["script-src", "style-src"]);
    expect(JSON.parse(read("tauri.conf.json")).app.withGlobalTauri ?? false).toBe(false);
    const html = new DOMParser().parseFromString(readFileSync(path.join(tauriRoot, "../index.html"), "utf8"), "text/html");
    expect(html.querySelector('meta[http-equiv="Content-Security-Policy"]')).toBeNull();
  }, 3000);
});
