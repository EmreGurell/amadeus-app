import { createContext, useContext, useMemo, type ReactNode } from "react";
import { defaultRehypePlugins, type AnimateOptions, type Components } from "streamdown";
import { MessageResponse } from "@/components/ai-elements/message";
import { SourceChip, type StreamingSource } from "@/components/beautiful-ui/streaming-text";
import { useReducedAppMotion } from "@/hooks/use-reduced-app-motion";

// The assistant reply's Markdown (Streamdown) inside the Beautiful UI Streaming Text frame.
//
// Word reveal and caret come from Streamdown itself (`animated`, `caret`, `isAnimating`), not from the upstream word
// timer: Streamdown splits the stream into blocks and re-parses only the last one, and its animate plugin gives the
// words that were already on screen a zero duration, so a token re-renders one block and fades in only its new words.
// A word timer over the whole text would re-run every token and fight the Markdown structure (code, tables, math).

const RESPONSE_ANIMATION: AnimateOptions = {
  animation: "blurIn",
  duration: 250,
  easing: "cubic-bezier(0.23, 1, 0.32, 1)",
  sep: "word",
  stagger: 40,
};

// A link becomes the inline source chip when its address is one of the turn's sources. The plugin runs after
// Streamdown's own (raw, sanitize, harden), so it sees the final, allowed href; it wraps each web link in a
// `source-ref` element, and the element decides at render time from the context below, so a source that arrives
// after the text still turns its links into chips (Streamdown does not re-render for a changed `components`).
const SOURCE_REF_TAG = "source-ref";

interface HastNode {
  type: string;
  tagName?: string;
  properties?: Record<string, unknown>;
  children?: HastNode[];
}

function wrapWebLinks(node: HastNode): void {
  if (!node.children) return;
  node.children = node.children.map((child) => {
    const href = child.type === "element" && child.tagName === "a" ? child.properties?.href : undefined;
    if (typeof href === "string" && /^https?:\/\//i.test(href)) {
      return { type: "element", tagName: SOURCE_REF_TAG, properties: { href }, children: [child] };
    }
    wrapWebLinks(child);
    return child;
  });
}

function rehypeSourceLinks() {
  return (tree: HastNode) => { wrapWebLinks(tree); };
}

const REHYPE_PLUGINS = [...Object.values(defaultRehypePlugins), rehypeSourceLinks];

/** The address a link and a source are compared by: no fragment, no trailing slash, host case folded. */
export function sourceUrlKey(url: string): string | null {
  try {
    const parsed = new URL(url);
    if (parsed.protocol !== "http:" && parsed.protocol !== "https:") return null;
    return `${parsed.protocol}//${parsed.host}${parsed.pathname.replace(/\/+$/, "")}${parsed.search}`;
  } catch {
    return null;
  }
}

interface ResponseSources {
  byKey: Map<string, StreamingSource[]>;
  onOpen?: (source: StreamingSource, anchor?: Element) => void;
  animate: boolean;
}

const ResponseSourcesContext = createContext<ResponseSources>({ byKey: new Map(), animate: false });

export function ResponseSourcesProvider({ sources, onOpen, animate, children }: {
  sources: StreamingSource[];
  onOpen?: (source: StreamingSource, anchor?: Element) => void;
  // A chip that appears while the answer streams pops in; a reloaded answer draws its chips at once.
  animate: boolean;
  children: ReactNode;
}) {
  const value = useMemo(() => {
    const byKey = new Map<string, StreamingSource[]>();
    for (const source of sources) {
      const key = sourceUrlKey(source.href);
      if (key) byKey.set(key, [...byKey.get(key) ?? [], source]);
    }
    return { byKey, onOpen, animate };
  }, [sources, onOpen, animate]);
  return <ResponseSourcesContext.Provider value={value}>{children}</ResponseSourcesContext.Provider>;
}

/** The source a link is drawn as: the one with exactly the link's address, else the first under the same key. */
export function matchLinkSource(href: string, byKey: Map<string, StreamingSource[]>): StreamingSource | undefined {
  const key = sourceUrlKey(href);
  const candidates = key ? byKey.get(key) : undefined;
  return candidates?.find((source) => source.href === href) ?? candidates?.[0];
}

function SourceRef({ href, children }: { href?: string; children?: ReactNode }) {
  const { byKey, onOpen, animate } = useContext(ResponseSourcesContext);
  const source = typeof href === "string" ? matchLinkSource(href, byKey) : undefined;
  // The match is only for the look (host monogram, title): the chip always opens the link's own address, since the
  // key drops a trailing slash and a fragment that the server may tell apart. Each chip shows its own source
  // (upstream pointed every citation at the first one).
  if (source && href) return <SourceChip source={{ ...source, href }} onOpen={onOpen} animate={animate} />;
  return <>{children}</>;
}

const COMPONENTS = { [SOURCE_REF_TAG]: SourceRef } as unknown as Components;

export function ResponseMarkdown({ text, streaming }: { text: string; streaming: boolean }) {
  const reducedMotion = useReducedAppMotion();
  return <MessageResponse className="bui-stream-markdown" isAnimating={streaming}
    animated={reducedMotion ? undefined : RESPONSE_ANIMATION} caret={streaming ? "block" : undefined}
    rehypePlugins={REHYPE_PLUGINS} components={COMPONENTS}>
    {text}
  </MessageResponse>;
}
