import path from "node:path";
import { fileURLToPath } from "node:url";
import react from "@vitejs/plugin-react";

const root = path.dirname(fileURLToPath(import.meta.url));

export default {
  plugins: [react()],
  resolve: { alias: {
    "@": path.join(root, "src"),
    "img-fx": path.join(root, "tests/mocks/img-fx.tsx"),
  } },
  test: {
    environment: "jsdom",
    globals: true,
    include: ["tests/*.test.ts", "tests/*.test.tsx"],
  },
};
