import { useMemo, type ComponentProps } from "react";
import { defaultRehypePlugins } from "streamdown";
import { MessageResponse } from "@/components/ai-elements/message";

// A bot's message in a group: Markdown, as in every other chat, with the names of the people in the room coloured.

interface HastNode {
  type: string;
  tagName?: string;
  value?: string;
  properties?: Record<string, unknown>;
  children?: HastNode[];
}

export const MENTION_RE = /(@(?:brand:)?[A-Za-z0-9._-]+)/g;
const MENTION_CLASS = "font-medium text-[color:var(--foreground)]";
// In code an @ is code; in a link it is part of the address.
const LEFT_ALONE = new Set(["code", "pre", "a"]);

function colourMentions(node: HastNode, isMember: (name: string) => boolean): void {
  if (!node.children) return;
  node.children = node.children.flatMap((child): HastNode[] => {
    if (child.type !== "text") {
      if (!LEFT_ALONE.has(child.tagName ?? "")) colourMentions(child, isMember);
      return [child];
    }
    const parts = (child.value ?? "").split(MENTION_RE);
    if (parts.length === 1) return [child];
    return parts.filter(Boolean).map((part) => part.startsWith("@") && isMember(part.slice(1))
      ? { type: "element", tagName: "span", properties: { className: MENTION_CLASS }, children: [{ type: "text", value: part }] }
      : { type: "text", value: part });
  });
}

function rehypeMentions({ names }: { names: string }) {
  const known = new Set(names.split(" "));
  return (tree: HastNode) => colourMentions(tree, (name) => known.has(name));
}

export function GroupMessageText({ text, members }: { text: string; members: readonly string[] }) {
  // Streamdown keeps one processor per plugin name and options, and MessageResponse does not redraw for new plugins:
  // so the names are the plugin's options, and the key.
  const names = [...members].sort().join(" ");
  const plugins = useMemo(() => [...Object.values(defaultRehypePlugins), [rehypeMentions, { names }]] as ComponentProps<typeof MessageResponse>["rehypePlugins"], [names]);
  return <MessageResponse key={names} rehypePlugins={plugins}>{text}</MessageResponse>;
}
