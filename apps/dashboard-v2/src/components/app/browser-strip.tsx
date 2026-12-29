import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore, type FormEvent, type KeyboardEvent, type MouseEvent, type ReactNode, type RefObject } from "react";
import { createPortal } from "react-dom";
import { ArrowLeft, Columns2, Globe, KeyRound, Maximize2, Minus, RotateCw, X } from "@/components/icons";
import { oneLine } from "@amadeus/chat-core/plain-text";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { useSideBrowser } from "@/components/app/workspace-columns";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { useChatBrowser, type ChatBrowserControls } from "@/hooks/use-chat-browser";
import type { ChatSubagent } from "@/hooks/use-subagents";
import type { Agent } from "@/lib/api";
import { agentFor } from "@/lib/brand-agent";
import { browserSiteLine, typedAddress, type BrowserDialog, type BrowserPictures } from "@/lib/chat-browser";
import { t } from "@amadeus/chat-core/i18n";

// Where the large view goes: the right web panel's tab, or a dialog in a window that has no such panel.
// A chat may have several pages (H9.1f): its own bot's (MAIN) and one of each sub-agent that opened one, by session. The large
// view shows one of them in front, or all side by side (split).
export const MAIN = "";
export interface BrowserPlace {
  large: boolean; target: HTMLElement | null; dialog: boolean; enlarge: (part?: string) => void; close: () => void;
  parts: string[]; front: string; split: boolean; setFront: (part: string) => void; setSplit: (split: boolean) => void;
  shows: (part: string) => boolean;
}
export function useBrowserPlace(browser: ChatBrowserControls, owner: string, active: boolean, others: string = ""): BrowserPlace {
  const side = useSideBrowser();
  const { setLarge } = browser;
  const [dialogOpen, setDialogOpen] = useState(false);
  const [wish, setFront] = useState(MAIN);
  const [split, setSplit] = useState(false);
  const mainOpen = browser.page !== null;
  const parts = useMemo(() => [...(mainOpen ? [MAIN] : []), ...(others ? others.split("|") : [])], [mainOpen, others]);
  const front = parts.includes(wish) ? wish : parts[0] ?? MAIN;
  useEffect(() => { setFront(MAIN); setSplit(false); setDialogOpen(false); }, [owner]);
  const mine = side !== null && side.owner === owner;
  const shown = mine && side.shown;
  const inPanel = side !== null;
  const large = inPanel ? shown : dialogOpen;
  const shows = (part: string) => large && parts.includes(part) && (split && parts.length > 1 || part === front);
  const mainShown = shows(MAIN);
  useEffect(() => { setLarge(mainShown); }, [mainShown, setLarge]);
  // The tab is this chat's while it is on screen and its page is open.
  const wanted = active && parts.length > 0;
  useEffect(() => { if (parts.length === 0) setDialogOpen(false); }, [parts.length]);
  const hide = side?.hide;
  useEffect(() => { if (wanted) return () => hide?.(owner); }, [wanted, hide, owner]);
  return {
    large, dialog: !inPanel, target: mine ? side.target : null,
    parts, front, split: split && parts.length > 1, setFront: (part) => { setFront(part); setSplit(false); }, setSplit, shows,
    enlarge: (part = MAIN) => { setFront(part); if (side) side.show(owner); else setDialogOpen(true); },
    close: () => { if (side) side.hide(owner); else setDialogOpen(false); },
  };
}

// The page's pictures as they come; children until there is one. On a canvas, without work of React's: WebKit keeps every
// picture an <img> has shown for a while, which at this pace is gigabytes. What comes while one is drawn is skipped but
// for the newest.
const CANVAS = typeof createImageBitmap === "function";
function Picture({ pictures, className, children }: { pictures: BrowserPictures; className: string; children: ReactNode }) {
  const image = useSyncExternalStore(pictures.subscribe, () => CANVAS ? pictures.has() : pictures.image);
  const canvas = useRef<HTMLCanvasElement>(null);
  const has = CANVAS && image !== null && image !== false;
  useEffect(() => {
    if (!has) return;
    let stopped = false;
    let drawing = false;
    let drawn: string | null = null;
    const draw = async () => {
      if (drawing) return;
      drawing = true;
      while (!stopped && pictures.image !== null && pictures.image !== drawn) {
        drawn = pictures.image;
        try {
          const bitmap = await createImageBitmap(new Blob([Uint8Array.from(atob(drawn), (letter) => letter.charCodeAt(0))], { type: "image/jpeg" }));
          const node = canvas.current;
          if (!stopped && node) {
            if (node.width !== bitmap.width || node.height !== bitmap.height) { node.width = bitmap.width; node.height = bitmap.height; }
            node.getContext("2d")?.drawImage(bitmap, 0, 0);
          }
          bitmap.close();
        } catch { /* a broken picture: the next one comes */ }
      }
      drawing = false;
    };
    void draw();
    const unsubscribe = pictures.subscribe(() => { void draw(); });
    return () => { stopped = true; unsubscribe(); };
  }, [pictures, has]);
  if (has) return <canvas ref={canvas} role="img" aria-label={t("Botun açtığı sayfa")} className={className} />;
  return image ? <img src={`data:image/jpeg;base64,${image}`} alt={t("Botun açtığı sayfa")} draggable={false} className={className} /> : children;
}

// The bot's browser page (H9.1c): a small live picture under the answer that used it, and the large view where the person takes the
// page over. The picture's buttons come with the pointer or the keyboard; while the person has the page,
// giving it back is always in sight. The page is a picture here; its words (a title, a message box) are untrusted and
// drawn as plain text.
export function BrowserCard({ browser, place, part = MAIN, agent }: { browser: ChatBrowserControls; place: BrowserPlace; part?: string; agent?: Agent }) {
  const { page, pictures, error, pending, watching, setWatching, act } = browser;
  if (!page) return null;
  const site = browserSiteLine(page);
  const whose = agent && <><AgentAvatar agent={agent} size={14} /><span className="max-w-[40%] shrink-0 truncate font-medium">{agent.name}</span></>;
  return <div data-browser-strip="" className="ml-9 flex min-w-0 flex-col items-start gap-1 text-[12px]">
    {watching ? <div data-browser-card="" className="group/browser relative aspect-[16/10] w-[340px] max-w-full overflow-hidden rounded-xl border border-panel-border bg-muted shadow-sm">
      <Picture pictures={pictures} className="size-full object-cover object-top">
        <span className="flex size-full items-center justify-center pb-6 text-muted-foreground">{t("Görüntü bekleniyor…")}</span></Picture>
      <button type="button" aria-label={agent ? t("{agentName} tarayıcısını büyüt", { agentName: agent.name }) : t("Tarayıcıyı büyüt")} onClick={() => place.enlarge(part)}
        className="absolute inset-0 flex items-center justify-center rounded-xl focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset">
        <span className={`flex size-full items-center justify-center bg-black/45 ${REVEAL}`}>
          <span className="inline-flex items-center gap-1.5 rounded-full bg-black/70 px-3 py-1.5 font-medium text-white"><Maximize2 aria-hidden="true" size={13} />{t("Büyüt")}</span>
        </span>
      </button>
      <div className={`absolute top-1.5 right-1.5 flex gap-1 ${REVEAL}`}>
        <button type="button" aria-label={t("Görüntüyü gizle")} title={t("Gizle")} onClick={() => setWatching(false)} className={ROUND}><Minus aria-hidden="true" size={13} /></button>
        <button type="button" aria-label={t("Botun tarayıcısını kapat")} title={t("Sayfayı kapat")} disabled={pending !== null} onClick={() => { void act("close"); }} className={ROUND}><X aria-hidden="true" size={13} /></button>
      </div>
      <div className="pointer-events-none absolute inset-x-0 bottom-0 flex min-w-0 items-center gap-1.5 bg-gradient-to-t from-black/90 via-black/70 to-transparent px-2.5 pt-7 pb-2 text-[12px] text-white">
        {whose ?? <Globe aria-hidden="true" size={12} className="shrink-0" />}
        <span className="min-w-0 flex-1 truncate">{page.control ? t("Tarayıcı sende: ") : ""}{site}</span>
        {page.control && <button type="button" disabled={pending !== null} onClick={() => { void act("release"); }}
          className="pointer-events-auto shrink-0 rounded-full bg-white px-2 py-0.5 font-medium text-black focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50">{t("Bota geri ver")}</button>}
      </div>
    </div> : <div className="flex max-w-full items-center gap-1">
      <button type="button" aria-label={t("Botun tarayıcısını göster")} onClick={() => setWatching(true)}
        className="inline-flex h-7 min-w-0 items-center gap-1.5 rounded-full border border-panel-border bg-surface-raised px-2.5 text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring">
        {whose ?? <Globe aria-hidden="true" size={13} className="shrink-0" />}<span className="min-w-0 truncate">{page.control ? t("Tarayıcı sende: ") : ""}{site}</span></button>
      {page.control && <button type="button" disabled={pending !== null} onClick={() => { void act("release"); }} className={BUTTON}>{t("Bota geri ver")}</button>}
    </div>}
    {error && !place.shows(part) && <span role="alert" className="max-w-full truncate text-error">{error}</span>}
  </div>;
}

// A sub-agent's page (H9.1f): its picture goes to cards, its large view to pane, both drawn elsewhere.
function SubagentPage({ subagent, agent, sessionId, shown, place, cards, pane }: { subagent: ChatSubagent; agent: Agent; sessionId: number; shown: boolean;
  place: BrowserPlace; cards: HTMLElement | null; pane: HTMLElement | null }) {
  const part = subagent.session_id;
  const browser = useChatBrowser({ sessionId, gatewaySessionId: part, part, calls: 1, turnActive: subagent.state === "working", shown });
  const { setLarge } = browser;
  const large = place.shows(part);
  useEffect(() => { setLarge(large); }, [large, setLarge]);
  const keys = useRef<HTMLTextAreaElement>(null);
  return <>
    {cards && createPortal(<BrowserCard browser={browser} place={place} part={part} agent={agent} />, cards)}
    {pane && large && browser.page && createPortal(<LargeView browser={browser} approvalWaiting={subagent.awaiting_approval} keys={keys} fill={!place.dialog} helper />, pane)}
  </>;
}

// The sub-agents of a chat that have a page open, in one string: the page's owners by session.
export const browserParts = (subagents: readonly ChatSubagent[]): string =>
  subagents.filter((subagent) => subagent.browser).map((subagent) => subagent.session_id).join("|");

export function BrowserLarge({ browser, place, approvalWaiting = false, subagents = NONE, agents = NO_AGENTS, assistantName = t("Sohbetin botu"), sessionId = null, shown = true, cards = null }: {
  browser: ChatBrowserControls; place: BrowserPlace; approvalWaiting?: boolean; subagents?: ChatSubagent[]; agents?: Agent[];
  assistantName?: string; sessionId?: number | null; shown?: boolean; cards?: HTMLElement | null }) {
  const keys = useRef<HTMLTextAreaElement>(null);
  const [panes, setPanes] = useState<Record<string, HTMLElement | null>>({});
  const paneRefs = useRef(new Map<string, (node: HTMLElement | null) => void>());
  const paneRef = useCallback((part: string) => {
    let ref = paneRefs.current.get(part);
    if (!ref) paneRefs.current.set(part, ref = (node) => setPanes((old) => old[part] === node ? old : { ...old, [part]: node }));
    return ref;
  }, []);
  const { page, pending } = browser;
  if (place.parts.length === 0) return null;
  const owners = new Map(subagents.map((subagent) => [subagent.session_id, subagent]));
  const nameOf = (part: string) => part === MAIN ? assistantName : agentFor(agents, owners.get(part)?.agent_id ?? "").name;
  const several = place.parts.length > 1;
  const control = page?.control === true && pending === null && place.front === MAIN;
  const view = <div data-browser-deck="" className="flex min-h-0 flex-1 flex-col">
    {several && <div role="group" aria-label={t("Botların tarayıcıları")} className="flex shrink-0 items-center gap-1 overflow-x-auto border-b border-border px-2 py-1.5">
      {place.parts.map((part) => <button key={part} type="button" aria-pressed={!place.split && part === place.front} onClick={() => place.setFront(part)}
        className={`${BUTTON} max-w-[200px] shrink ${!place.split && part === place.front ? "bg-muted text-foreground" : ""}`}>
        {part === MAIN ? <Globe aria-hidden="true" size={13} className="shrink-0" /> : <AgentAvatar agent={agentFor(agents, owners.get(part)?.agent_id ?? "")} size={14} />}
        <span className="truncate">{nameOf(part)}</span></button>)}
      <button type="button" aria-pressed={place.split} onClick={() => place.setSplit(!place.split)} className={`${BUTTON} ml-auto ${place.split ? "bg-muted text-foreground" : ""}`}>
        <Columns2 aria-hidden="true" size={13} />{t("Hepsini göster")}</button>
    </div>}
    <div className="flex min-h-0 flex-1 flex-col overflow-y-auto">
      {place.parts.filter(place.shows).map((part) => <section key={part} aria-label={several ? nameOf(part) : undefined}
        className={`flex min-h-0 flex-1 flex-col ${place.split ? "min-h-[260px] border-b border-border last:border-b-0" : ""}`}>
        {place.split && <p className="flex shrink-0 items-center gap-1.5 px-3 pt-2 text-[12px] font-medium">{nameOf(part)}</p>}
        {part === MAIN ? page && <LargeView browser={browser} approvalWaiting={approvalWaiting} keys={keys} fill={!place.dialog} />
          : <div ref={paneRef(part)} className="flex min-h-0 flex-1 flex-col" />}
      </section>)}
    </div>
  </div>;
  const pages = sessionId !== null && place.parts.filter((part) => part !== MAIN).map((part) => {
    const subagent = owners.get(part);
    return subagent && <SubagentPage key={part} subagent={subagent} agent={agentFor(agents, subagent.agent_id)} sessionId={sessionId} shown={shown}
      place={place} cards={cards} pane={panes[part] ?? null} />;
  });
  if (!place.dialog) return <>{place.target && place.large ? createPortal(view, place.target) : null}{pages}</>;
  return <><Dialog open={place.large} onOpenChange={(open) => { if (!open) place.close(); }}>
    {place.large && <DialogContent className="flex max-h-[calc(100vh-2rem)] w-[min(1280px,calc(100vw-2rem))] max-w-none flex-col gap-0 overflow-hidden p-0 pt-9 pb-3 sm:max-w-none"
      onOpenAutoFocus={(event) => { if (keys.current) { event.preventDefault(); if (!page?.dialog) keys.current.focus(); } }}
      onEscapeKeyDown={(event) => { if (control) event.preventDefault(); }}
      onInteractOutside={(event) => { if (control) event.preventDefault(); }}>
      <DialogTitle className="sr-only">{t("Botun tarayıcısı")}</DialogTitle>
      <DialogDescription className="sr-only">{page ? browserSiteLine(page) : t("Yardımcı botun sayfası")}</DialogDescription>
      {view}
    </DialogContent>}
  </Dialog>{pages}</>;
}

const NONE: ChatSubagent[] = [];
const NO_AGENTS: Agent[] = [];

// Shown under the pointer or when the keyboard is in the card (not after a click).
const REVEAL = "opacity-0 transition-opacity duration-150 group-hover/browser:opacity-100 group-has-[:focus-visible]/browser:opacity-100";
const ROUND = "inline-flex size-6 items-center justify-center rounded-full bg-black/70 text-white transition-colors hover:bg-black focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50";

// helper: a sub-agent's page.
function LargeView({ browser, approvalWaiting, keys, fill, helper = false }: { browser: ChatBrowserControls; approvalWaiting: boolean; keys: RefObject<HTMLTextAreaElement | null>; fill: boolean; helper?: boolean }) {
  const { page, pictures, error, pending, act, input, resize } = browser;
  const picture = useRef<HTMLDivElement>(null);
  const control = page?.control === true && pending === null;
  const boxOpen = page?.dialog != null;
  useEffect(() => { if (control && !boxOpen) keys.current?.focus(); }, [control, boxOpen, keys]);
  // The wheel must not scroll what is behind; React's own wheel listener cannot stop it.
  const wheel = useRef<(event: WheelEvent) => void>(() => {});
  wheel.current = (event) => {
    event.preventDefault();
    if (!control || boxOpen) return;
    const at = place(event);
    const lines = event.deltaMode === 1 ? 32 : 1;
    if (at && event.deltaY) input({ type: "scroll", ...at, dy: Math.max(-3000, Math.min(3000, event.deltaY * lines)) });
  };
  useEffect(() => {
    const node = picture.current;
    if (!node) return;
    const listen = (event: WheelEvent) => wheel.current(event);
    node.addEventListener("wheel", listen, { passive: false });
    return () => node.removeEventListener("wheel", listen);
  }, []);
  // In the panel the page's window takes the panel's shape, so it reaches down to the bottom; its own size again after.
  const area = useRef<HTMLDivElement>(null);
  const pageWidth = page?.width ?? 1280;
  useEffect(() => {
    const node = area.current;
    if (!fill || !node) return;
    let timer: ReturnType<typeof setTimeout> | null = null;
    const fit = () => {
      if (timer) clearTimeout(timer);
      timer = setTimeout(() => { if (node.clientWidth > 0 && node.clientHeight > 0) resize(Math.round(pageWidth * node.clientHeight / node.clientWidth)); }, 250);
    };
    const observer = new ResizeObserver(fit);
    observer.observe(node);
    fit();
    return () => { observer.disconnect(); if (timer) clearTimeout(timer); resize(0); };
  }, [fill, pageWidth, resize]);
  if (!page) return null;

  function place(event: { clientX: number; clientY: number }): { x: number; y: number } | null {
    const box = picture.current?.getBoundingClientRect();
    if (!page || !box || box.width === 0 || box.height === 0) return null;
    const x = (event.clientX - box.left) / box.width * page.width;
    const y = (event.clientY - box.top) / box.height * page.height;
    return x >= 0 && y >= 0 && x < page.width && y < page.height ? { x, y } : null;
  }
  const click = (event: MouseEvent) => {
    if (!control || boxOpen) return;
    const at = place(event);
    if (at) input({ type: "click", ...at, clicks: Math.min(Math.max(event.detail, 1), 3) });
    keys.current?.focus();
  };
  const typed = () => {
    const field = keys.current;
    if (!field?.value) return;
    input({ type: "text", text: field.value });
    field.value = "";
  };
  const pressed = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (event.nativeEvent.isComposing || event.keyCode === 229) return;
    if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "a") {
      event.preventDefault();
      input({ type: "key", key: "SelectAll" });
      return;
    }
    if (event.metaKey || event.ctrlKey || event.altKey || !KEYS.has(event.key)) return;
    event.preventDefault();
    event.stopPropagation(); // Tab is the page's, not the app's
    typed();
    input({ type: "key", key: event.key, ...(event.shiftKey ? { shift: true } : {}) });
  };

  return <div data-browser-view="" className="flex min-h-0 flex-1 flex-col text-foreground">
    <div className="flex h-11 shrink-0 items-center gap-1 border-b border-border px-2">
      <AddressBar key={page.url} url={page.url} disabled={!control || boxOpen} onOpen={(url) => { input({ type: "open", url }); keys.current?.focus(); }}
        onBack={() => input({ type: "back" })} onReload={() => input({ type: "reload" })} />
      {page.control
        ? <button type="button" disabled={pending !== null} onClick={() => { void act("release"); }} className={PRIMARY}>{t("Bota geri ver")}</button>
        : <button type="button" disabled={pending !== null} onClick={() => { void act("take"); }} className={PRIMARY}>
          {pending === "take" ? t("Botun adımı bitiyor…") : t("Kontrolü al")}</button>}
    </div>
    <div className="flex shrink-0 items-center gap-2 px-3 py-2 text-[12px] text-muted-foreground"><p className="min-w-0 flex-1">
      {page.control && page.window ? t("Site ayrı bir pencere açtı. İşin bitince kendisi kapanır; kapanmazsa sen kapat.")
        : page.control ? t("Kontrol sende, bot bekliyor. Yazdıkların yalnız bu sayfaya gider. ") + (helper ? t("Bitince geri ver ve yardımcı bota yaz.") : t("Bitince geri ver ve sohbete yaz."))
        : approvalWaiting ? t("Bot senden onay bekliyor: kart sohbette.") : t("Bot çalışırken izliyorsun.")}
    </p>
      {page.control && page.window && <button type="button" disabled={pending !== null || boxOpen} onClick={() => { input({ type: "close" }); keys.current?.focus(); }}
        className={`${BUTTON} border border-panel-border`}>{t("Pencereyi kapat")}</button>}
      {page.site && (page.saved && page.signedIn
        ? <span className="inline-flex shrink-0 items-center gap-1" title={t("Hangi botların kullanacağını Ayarlar, Güvenlik'ten seçersin.")}><KeyRound aria-hidden="true" size={12} />{t("Giriş hatırlanıyor")}</span>
        : page.control && <button type="button" disabled={pending !== null || boxOpen} onClick={() => { void act("remember"); }} className={`${BUTTON} border border-panel-border`}
          title={t("Bu bot {site} sitesine sonra da senin girişinle girebilir. Ayarlar, Güvenlik'ten değiştirirsin.", { site: page.site })}>
          <KeyRound aria-hidden="true" size={12} />{pending === "remember" ? t("Kaydediliyor…") : t("Girişimi hatırla")}</button>)}
    </div>
    <div ref={area} className={fill ? "min-h-0 flex-1" : "shrink-0 px-3"} style={fill ? { containerType: "size" } : undefined}>
      <div className="relative mx-auto" style={fill ? { width: `min(100cqw, calc(100cqh * ${page.width / page.height}))` } : { maxWidth: `max(280px, calc((100vh - 11rem) * ${page.width / page.height}))` }}>
      <div ref={picture} data-browser-picture="" onClick={click} style={{ aspectRatio: `${page.width} / ${page.height}` }}
        className={`flex w-full items-center justify-center overflow-hidden bg-muted ${fill ? "" : "rounded-[3px]"} ${control ? "cursor-pointer outline-1 -outline-offset-1 outline-ring" : ""}`}>
        <Picture pictures={pictures} className="size-full select-none"><span className="text-muted-foreground">{t("Görüntü bekleniyor…")}</span></Picture>
      </div>
      {page.control && <textarea ref={keys} aria-label={t("Sayfaya yaz")} autoComplete="off" autoCorrect="off" autoCapitalize="off" spellCheck={false}
        onInput={(event) => { if (!(event.nativeEvent as InputEvent).isComposing) typed(); }} onCompositionEnd={typed} onKeyDown={pressed}
        className="pointer-events-none absolute bottom-0 left-0 size-px resize-none opacity-0" />}
      {page.dialog && page.control && <PageDialog key={page.dialog.id} dialog={page.dialog}
        onAnswer={(accept, text) => input({ type: "dialog", box: page.dialog?.id ?? 0, accept, ...(text ? { text } : {}) })} />}
    </div></div>
    {error && <p role="alert" className="shrink-0 px-3 py-2 text-[12px] text-error">{error}</p>}
  </div>;
}

function AddressBar({ url, disabled, onOpen, onBack, onReload }: { url: string; disabled: boolean;
  onOpen: (url: string) => void; onBack: () => void; onReload: () => void }) {
  const [value, setValue] = useState(url);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    const address = typedAddress(value);
    if (address) onOpen(address);
  };
  return <form onSubmit={submit} className="flex min-w-0 flex-1 items-center gap-1">
    <button type="button" aria-label={t("Önceki sayfa")} disabled={disabled} onClick={onBack} className={BUTTON}><ArrowLeft aria-hidden="true" size={13} /></button>
    <button type="button" aria-label={t("Sayfayı yenile")} disabled={disabled} onClick={onReload} className={BUTTON}><RotateCw aria-hidden="true" size={13} /></button>
    <input aria-label={t("Adres")} value={value} disabled={disabled} onChange={(event) => setValue(event.target.value)} spellCheck={false} autoCapitalize="off" autoCorrect="off"
      className="mx-1 h-[30px] min-w-0 flex-1 rounded-2xl bg-card px-3 text-center text-[12px] text-muted-foreground outline-none focus:text-foreground focus:ring-1 focus:ring-ring" />
  </form>;
}

// A message box the page opened: the page waits for the answer. It may come up while the person types, so a question
// starts on its "no".
function PageDialog({ dialog, onAnswer }: { dialog: BrowserDialog; onAnswer: (accept: boolean, text?: string) => void }) {
  const [value, setValue] = useState("");
  const [sent, setSent] = useState(false);
  const leaving = dialog.kind === "beforeunload"; // the browser's own question, without words of the page
  const answer = (accept: boolean) => { setSent(true); onAnswer(accept, dialog.kind === "prompt" && accept ? value : undefined); };
  return <div className="absolute inset-0 flex items-start justify-center bg-black/30 p-6">
    <form role="alertdialog" aria-label={t("Sayfanın sorusu")} onSubmit={(event) => { event.preventDefault(); answer(true); }}
      className="flex w-full max-w-sm flex-col gap-3 rounded-sm border border-panel-border bg-popover p-3 text-[13px]">
      <p className="text-[12px] text-muted-foreground">{t("Sayfa soruyor")}</p>
      <p className="break-words">{leaving ? t("Kaydedilmemiş bilgi olabilir. Sayfadan ayrılınsın mı?") : oneLine(dialog.message, 300)}</p>
      {dialog.kind === "prompt" && <input aria-label={t("Yanıt")} autoFocus value={value} onChange={(event) => setValue(event.target.value)}
        className="h-7 rounded-[3px] border border-panel-border bg-background px-2 outline-none focus-visible:ring-1 focus-visible:ring-ring" />}
      <div className="flex justify-end gap-2">
        {dialog.kind !== "alert" && <button type="button" disabled={sent} autoFocus={dialog.kind === "confirm" || leaving} onClick={() => answer(false)} className={BUTTON}>{t("İptal")}</button>}
        <button type="submit" disabled={sent} autoFocus={dialog.kind === "alert"} className={PRIMARY}>{t("Tamam")}</button>
      </div>
    </form>
  </div>;
}

const KEYS = new Set(["Enter", "Tab", "Escape", "Backspace", "Delete", "ArrowLeft", "ArrowUp", "ArrowRight", "ArrowDown", "Home", "End", "PageUp", "PageDown"]);
const BUTTON = "inline-flex h-6 shrink-0 items-center gap-1 rounded-[3px] px-1.5 text-[12px] text-muted-foreground transition-colors hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring disabled:pointer-events-none disabled:opacity-50";
const PRIMARY = "inline-flex h-7 shrink-0 items-center rounded-[3px] bg-primary px-2.5 text-[12px] font-medium text-primary-foreground transition-opacity hover:opacity-90 focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring disabled:pointer-events-none disabled:opacity-50";
