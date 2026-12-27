import { BRAND_MARKS } from "@/lib/brand-marks";

/** A name with a logo: one of BRAND_MARKS, or one of the marks the app draws itself (mcp-icon.tsx). */
export type Brand = string;

const DRAWN = new Set(["context7", "discord", "exa", "excalidraw", "figma", "github", "gmail", "microsoft", "obsidian", "penpot", "playwright", "searxng"]);
// Ordinary words too: they mean the brand only when nothing else is in the name ("render", not "video render").
const ORDINARY = new Set(["box", "chrome", "elastic", "linear", "neon", "railway", "render", "sanity", "unity", "unreal", "zoom"]);
const NOISE = new Set(["mcp", "server", "plugin", "official", "skills", "devtools", "docs", "search", "learn"]);

const known = (word: string) => DRAWN.has(word) || Object.hasOwn(BRAND_MARKS, word);

/** The brand a connection or a store entry belongs to, from its name and then its address; null when unsure. */
export function brandOf(name: string, url?: string): Brand | null {
  const words = name.toLocaleLowerCase("en-US").replace(/context[\s-]7/g, "context7").replace(/hugging[\s-]face/g, "huggingface")
    .split(/[^\p{L}\p{N}]+/u).filter((word) => word && !NOISE.has(word));
  const found = words.find((word) => known(word) && (words.length === 1 || !ORDINARY.has(word)));
  if (found) return found;
  if (!url) return null;
  try {
    const { hostname } = new URL(url);
    // Anyone can publish under these names; they say nothing about who runs the page.
    if (/\.(github\.io|vercel\.app|netlify\.app|railway\.app)$/.test(hostname)) return null;
    // The registrable part only: "github.example.com" is not GitHub.
    const host = hostname.split(".").at(-2);
    if (host === "githubcopilot") return "github";
    return host && known(host) ? host : null;
  } catch {
    return null;
  }
}
