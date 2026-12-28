import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import path from "node:path";
import process from "node:process";
import { readFileSync } from "node:fs";
import { execFileSync } from "node:child_process";

// The Tauri bundle version is the app's real version; package.json is not used for the label.
function bundleVersion(): string {
  try { return JSON.parse(readFileSync(path.resolve(__dirname, "src-tauri/tauri.conf.json"), "utf8")).version ?? ""; } catch { return ""; }
}
function gitShortHash(): string {
  try { return execFileSync("git", ["rev-parse", "--short=7", "HEAD"], { cwd: __dirname, stdio: ["ignore", "pipe", "ignore"] }).toString().trim(); } catch { return ""; }
}
const host = process.env.TAURI_DEV_HOST;

// https://vite.dev/config/
export default defineConfig(({ command, mode }) => ({
  define: {
    __APP_BUILD__: JSON.stringify({ version: bundleVersion(), commit: gitShortHash(), date: new Date().toISOString().slice(0, 10), mode }), __BROWSER_SPIKE_PROBE__: JSON.stringify(command === "serve" && !!process.env.AMADEUS_BROWSER_SPIKE_PROBE) },
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: {
      "@": path.resolve(__dirname, "./src"),
    },
  },

  // Vite options tailored for Tauri development and only applied in `tauri dev` or `tauri build`
  //
  // 1. prevent Vite from obscuring rust errors
  clearScreen: false,
  // splash.html: the small window at the start of a released app (src/splash).
  build: { rollupOptions: { input: [path.resolve(__dirname, "index.html"), path.resolve(__dirname, "splash.html")] } },
  // 2. tauri expects a fixed port, fail if that port is not available
  server: {
    port: 1420,
    strictPort: true,
    host: host || false,
    hmr: host
      ? {
          protocol: "ws",
          host,
          port: 1421,
        }
      : undefined,
    watch: {
      // 3. tell Vite to ignore watching `src-tauri`
      ignored: ["**/src-tauri/**"],
    },
  },
}));
