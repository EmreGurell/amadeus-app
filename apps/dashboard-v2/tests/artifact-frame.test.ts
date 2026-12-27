// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ARTIFACT_CSP, ARTIFACT_SANDBOX, artifactDocument } from "@/lib/artifact-frame";

// H7.3d-2: how a page the model wrote is kept apart from the app. What these attributes do in the real WebKit was measured
// apart from this suite (jsdom enforces none of it); here their exact form is fixed.

const CSP_META = `<meta http-equiv="Content-Security-Policy" content="${ARTIFACT_CSP}">`;
const META = `${CSP_META}<meta http-equiv="x-dns-prefetch-control" content="off">`;
const tauriRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../src-tauri");
const read = (name: string) => readFileSync(path.join(tauriRoot, name), "utf8");
const parse = (html: string) => new DOMParser().parseFromString(html, "text/html");
// The frame that holds the page, inside the one that only holds it.
const pageFrame = (html: string) => {
  const frames = parse(artifactDocument(html)).querySelectorAll("iframe");
  expect(frames).toHaveLength(1);
  return frames[0]!;
};

describe("artifact frame", () => {
  it("allows scripts and nothing else", () => {
    expect(ARTIFACT_SANDBOX).toBe("allow-scripts");
  });

  it("has a policy without any network", () => {
    expect(ARTIFACT_CSP.split("; ")).toEqual(["default-src 'none'", "script-src 'unsafe-inline'", "style-src 'unsafe-inline'",
      "img-src data: blob:", "font-src data:", "media-src data: blob:", "connect-src 'none'", "frame-src 'none'", "form-action 'none'",
      "base-uri 'none'"]);
  });

  // A frame may always navigate itself, whatever its own policy says; only the policy of the document around it
  // (frame-src) can refuse that. So the page is in a second frame, in a document of the client's own.
  it("puts the page in a second frame, its policy first in both documents", () => {
    const html = artifactDocument("<p>merhaba</p>");
    expect(html.startsWith(META)).toBe(true);
    const frame = pageFrame("<p>merhaba</p>");
    expect(frame.getAttribute("srcdoc")).toBe(`${META}<p>merhaba</p>`);
    expect(Object.fromEntries([...frame.attributes].filter(({ name }) => name !== "srcdoc").map(({ name, value }) => [name, value])))
      .toEqual({ sandbox: "allow-scripts", allow: "", referrerpolicy: "no-referrer" });
    // Nothing of the client's own document runs a script.
    expect(parse(html).querySelector("script")).toBeNull();
  });

  it.each([
    ["an early policy", `<meta http-equiv="Content-Security-Policy" content="default-src *"><p>x</p>`],
    ["a closed head", `</head></html><!doctype html><html><head><base href="https://example.com/"></head><body>x</body></html>`],
    ["an attribute's end", `"></iframe><script>top.x = 1</script><iframe srcdoc="`],
    ["an escaped attribute's end", `&quot;></iframe><script>1</script>&#34;&amp;quot;`],
    ["an open comment", `--><!-- </iframe><!--`],
    ["a document of its own", `\u{FEFF}<!doctype html><html lang="tr"><head><meta charset="utf-8"><title>R</title></head><body class="a">x</body></html>`],
  ])("a page that starts with %s does not get before the policy or out of its frame", (_name, page) => {
    const frame = pageFrame(page);
    expect(frame.getAttribute("srcdoc")).toBe(META + page);
    expect(parse(artifactDocument(page)).querySelector("script, base")).toBeNull();
    const first = parse(frame.getAttribute("srcdoc")!).head.firstElementChild!;
    expect(first.outerHTML).toBe(CSP_META);
  });

  // No policy stops these in WebKit: a name lookup for dns-prefetch, a lookup and a connection for preconnect (measured).
  it.each(["dns-prefetch", "preconnect", "prefetch", "preload", "modulepreload", "prerender", "PreConnect", "x\n preconnect"])(
    "takes a <link rel=%j> out of the page, wherever it stands", (rel) => {
      const link = `<link href="//x.invalid" rel='${rel}'>`;
      const page = parse(pageFrame(`<html lang="tr"><head>${link}<link rel="icon" href="data:,"><title>R</title></head><body class="a"><p>bir &amp; iki</p>${link}<script>var a = "<b>" && 1</script></body></html>`)
        .getAttribute("srcdoc")!);
      expect([...page.querySelectorAll("link")].map((each) => each.rel)).toEqual(["icon"]);
      expect(page.head.firstElementChild!.outerHTML).toBe(CSP_META);
      expect([page.title, page.body.querySelector("p")!.textContent, page.querySelector("script")!.textContent])
        .toEqual(["R", "bir & iki", `var a = "<b>" && 1`]);
      expect([page.documentElement.lang, page.body.className]).toEqual(["tr", "a"]);
    });

  it("leaves a page without such a link as it was written, also one that only speaks of them", () => {
    const page = `<!doctype html><P>x<!-- <link rel="preconnect"> --><script>"<link rel='preload'>"</script><link rel=icon href=data:,>`;
    expect(pageFrame(page).getAttribute("srcdoc")).toBe(META + page);
  });
});

// src-tauri/src/frame_guard.js, run by the webview at the start of every frame's document, before the page's own scripts.
describe("subframe guard", () => {
  // A document and its classes of their own, as the guard changes both.
  const run = (top: string[] | undefined | null, main = false, change: (window: Record<string, unknown>) => void = () => {}) => {
    class Bridge { get messageHandlers() { return { ipc: {} }; } }
    const own = document.body.appendChild(document.createElement("iframe")).contentWindow as unknown as Record<string, unknown>;
    const window: Record<string, unknown> = { webkit: new Bridge(), RTCPeerConnection: class {}, webkitRTCPeerConnection: class {},
      WebTransport: class {}, fetch: () => {}, location: top === null ? {} : { ancestorOrigins: top }, stop: vi.fn(),
      document: own.document, HTMLLinkElement: own.HTMLLinkElement, MutationObserver: own.MutationObserver };
    (own.document as Document).body.innerHTML = "<p>sayfa</p>";
    window.top = main ? window : {};
    change(window);
    new Function("window", read("src/frame_guard.js"))(window);
    return window;
  };
  const isClosed = (window: Record<string, unknown>) => {
    const stopped = (window.stop as ReturnType<typeof vi.fn>).mock.calls.length > 0;
    const empty = (window.document as Document).childNodes.length === 0;
    expect(stopped).toBe(empty);
    return stopped;
  };
  beforeEach(() => { vi.spyOn(console, "error").mockImplementation(() => {}); });
  afterEach(() => { vi.restoreAllMocks(); document.body.replaceChildren(); });
  const bridgeOf = (window: Record<string, unknown>) => window.webkit as { messageHandlers?: unknown };

  it.each([[["tauri://localhost"]], [["null", "tauri://localhost"]], [["null", "http://tauri.localhost"]], [["null", "http://localhost:1420"]],
    [["null"]], [[]], [undefined], [null]])("takes the app's message channel and WebRTC from a frame under %j", (above) => {
    const window = run(above as string[]);
    expect(bridgeOf(window).messageHandlers).toBeUndefined();
    const getter = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(window.webkit), "messageHandlers")?.get;
    expect(getter).toBeUndefined();
    expect([window.RTCPeerConnection, window.webkitRTCPeerConnection, window.WebTransport]).toEqual([undefined, undefined, undefined]);
    // A page cannot put one back over it, and the rest of the frame is as it was.
    expect(Object.getOwnPropertyDescriptor(window, "RTCPeerConnection")).toMatchObject({ writable: false, configurable: false });
    expect(window.fetch).toBeTypeOf("function");
    expect(isClosed(window)).toBe(false);
  });

  // What WebKit has is removable today (measured); one that is not must cost the page, not the app.
  const pin = (owner: object, name: string, value: PropertyDescriptor) => Object.defineProperty(owner, name, { ...value, configurable: false });
  it.each<[string, (window: Record<string, unknown>) => void]>([
    ["a channel that cannot be removed from the prototype", (window) => pin(Object.getPrototypeOf(window.webkit), "messageHandlers", { get: () => ({ ipc: {} }) })],
    ["a channel that cannot be removed from the object", (window) => pin(window.webkit as object, "messageHandlers", { get: () => ({ ipc: {} }) })],
    ["a channel that sits further up", (window) => Object.setPrototypeOf(Object.getPrototypeOf(window.webkit), { get messageHandlers() { return { ipc: {} }; } })],
    ["WebRTC that cannot be removed", (window) => pin(window, "RTCPeerConnection", { value: class {}, writable: false })],
    ["a browser without the link class", (window) => { delete window.HTMLLinkElement; }],
  ])("closes the document over %s", (_name, change) => {
    expect(isClosed(run(["null", "tauri://localhost"], false, change))).toBe(true);
    expect(console.error).toHaveBeenCalled();
    // The app's own document and a website's frames are never closed.
    expect(isClosed(run(["tauri://localhost"], true, change))).toBe(false);
    expect(isClosed(run(["https://example.com"], false, change))).toBe(false);
  });

  it("closes the document even when one step of closing fails", () => {
    const window = run(["tauri://localhost"], false, (each) => {
      pin(each, "WebTransport", { value: class {}, writable: false });
      each.stop = vi.fn(() => { throw new Error("no"); });
    });
    expect(isClosed(window)).toBe(true);
  });

  it("runs twice in one window without closing it", () => {
    const window = run(["tauri://localhost"]);
    new Function("window", read("src/frame_guard.js"))(window);
    expect(isClosed(window)).toBe(false);
  });

  // The lookup starts as the element enters the document, before any observer hears of it. So the usual ways a script
  // makes such a link are refused, and what came in another way is only taken out afterwards.
  it("keeps resource hints out of the document", async () => {
    const page = run(["null", "tauri://localhost"]).document as Document;
    const link = (make: (each: HTMLLinkElement) => void) => {
      const each = page.createElement("link");
      each.href = "//x.invalid";
      make(each);
      return each;
    };
    expect(link((each) => { each.rel = "dns-prefetch"; }).rel).toBe("");
    expect(link((each) => { each.setAttribute("REL", "x PreConnect"); }).rel).toBe("");
    const style = link((each) => { each.rel = "stylesheet"; each.setAttribute("title", "preload"); });
    expect([style.rel, style.title]).toEqual(["stylesheet", "preload"]);
    page.body.append(style);
    page.body.insertAdjacentHTML("beforeend", `<div><link rel="preconnect" href="//x.invalid"><link rel="icon" href="data:,"></div>`);
    const late = link(() => {});
    page.body.append(late);
    late.relList.add("preload");
    await Promise.resolve();
    expect([...page.querySelectorAll("link")].map((each) => each.rel)).toEqual(["stylesheet", "icon"]);
  });

  it("leaves the links of the app and of websites alone", () => {
    for (const page of [run(["tauri://localhost"], true), run(["https://example.com"])].map((window) => window.document as Document)) {
      const each = page.createElement("link");
      each.rel = "preconnect";
      expect(each.rel).toBe("preconnect");
    }
  });

  it("leaves the app's own document and the frames of a website in the built-in browser as they are", () => {
    for (const window of [run(["tauri://localhost"], true), run(["https://example.com"]), run(["https://a.example", "http://localhost:3000"])]) {
      expect(bridgeOf(window).messageHandlers).toBeDefined();
      expect(window.RTCPeerConnection).toBeDefined();
    }
  });

  it("is registered for every frame of every webview", () => {
    expect(read("src/lib.rs")).toContain(".plugin(frame_guard::init())");
    expect(read("src/frame_guard.rs")).toContain(".js_init_script_on_all_frames(include_str!(\"frame_guard.js\"))");
  });
});
