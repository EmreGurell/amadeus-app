// Builds the render-cost page (see README.md) with the app's own plugins and aliases.
import path from "node:path";
import { fileURLToPath } from "node:url";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { defineConfig } from "vite";

const here = path.dirname(fileURLToPath(import.meta.url));
const app = path.resolve(here, "../..");

export default defineConfig({
  // The app folder, not this one: Tailwind only writes the classes it finds under the root.
  root: app,
  base: "./",
  define: { __APP_BUILD__: JSON.stringify({ version: "", commit: "", date: "", mode: "bench" }), __BROWSER_SPIKE_PROBE__: "false" },
  plugins: [react(), tailwindcss()],
  resolve: { alias: { "@": path.join(app, "src") } },
  build: { emptyOutDir: true, chunkSizeWarningLimit: 20_000, rollupOptions: { input: path.join(here, "index.html") } },
});
