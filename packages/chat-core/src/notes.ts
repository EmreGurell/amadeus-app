// The person's notes as both clients show them (H4.4).

export const noteTitle = (path: string) => (path.split("/").pop() ?? path).replace(/\.md$/i, "");
export const noteFolder = (path: string) => path.split("/").slice(0, -1).join("/");

export const NOTE_LINK_PREFIX = "#not/";

// The note as it is shown: without its property block, and with [[links]] and ![[embeds]] outside code as ordinary Markdown.
export function noteMarkdown(content: string): string {
  const body = content.replace(/^---[ \t]*\r?\n(?:[\s\S]*?\r?\n)?---[ \t]*(?:\r?\n|$)/, "");
  return body.split(/(```[\s\S]*?(?:```|$)|~~~[\s\S]*?(?:~~~|$)|`[^`\n]*`)/).map((part, index) => index % 2 === 1 ? part
    : part.replace(/(!?)\[\[([^[\]\n]+)\]\]/g, (_, embed: string, inner: string) => {
      const [address = "", ...alias] = inner.split(/\\?\|/);
      const target = (address.split("#")[0] ?? "").trim();
      const label = (embed ? address : alias.join("|") || address).trim().replace(/[\\[\]*_<>]/g, "\\$&");
      if (!target) return label;
      return `[${label}](${NOTE_LINK_PREFIX}${encodeURIComponent(target).replace(/[()]/g, (c) => c === "(" ? "%28" : "%29")})`;
    })).join("");
}
