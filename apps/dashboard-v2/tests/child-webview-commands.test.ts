import { readFileSync, readdirSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";

const source = path.resolve(import.meta.dirname, "../src-tauri/src");
describe("commands remain callable while main has native children", () => {
  it("never extracts WebviewWindow from an IPC command", () => {
    const failures: string[] = [];
    for (const file of readdirSync(source).filter(name => name.endsWith(".rs"))) {
      const text = readFileSync(path.join(source, file), "utf8");
      for (const command of text.matchAll(/#\[tauri::command[^\]]*\]\s*pub(?:\([^)]*\))?\s+(?:async\s+)?fn\s+(\w+)\s*\(([^]*?)\)\s*(?:->|\{)/g)) {
        if (/\bWebviewWindow\b/.test(command[2])) failures.push(`${file}:${command[1]}`);
      }
    }
    expect(failures).toEqual([]);
  });
  it("uses independent window/webview lookups for main in product code", () => {
    const failures = readdirSync(source).filter(file => file.endsWith(".rs") && file !== "browser_spike.rs")
      .filter(file => /get_webview_window\("main"\)/.test(readFileSync(path.join(source, file), "utf8")));
    expect(failures).toEqual([]);
  });
});
