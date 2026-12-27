import { motion } from "motion/react";
import { useReducedAppMotion } from "@/hooks/use-reduced-app-motion";
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { invoke } from "@tauri-apps/api/core";
import { openUrl } from "@tauri-apps/plugin-opener";
import { ArrowLeft, ArrowRight, MoreHorizontal, RotateCw } from "@/components/icons";
import { normalizePreviewUrl } from "@/lib/preview-url";
import { createNativeBrowser, type BrowserEvent } from "@/lib/native-browser";
import { useSessionVisible } from "@/components/ui/session-visibility";
import { t } from "@amadeus/chat-core/i18n";
type PreviewPanelProps = { id: number; initialUrl: string; active: boolean; onNavigate: (url: string) => void };
const buttonClass = "flex size-7 shrink-0 items-center justify-center rounded-sm text-muted-foreground hover:bg-accent hover:text-foreground disabled:opacity-40";

export function PreviewPanel({ id, initialUrl, active, onNavigate }: PreviewPanelProps) {
  const reducedMotion = useReducedAppMotion();
  const [url, setUrl] = useState(() => normalizePreviewUrl(initialUrl) ?? "");
  const [draft, setDraft] = useState(url);
  const [error, setError] = useState<string | null>(null);
  const [failed, setFailed] = useState(false);
  const [loading, setLoading] = useState(false);
  const [title, setTitle] = useState("");
  const menuButton = useRef<HTMLButtonElement>(null);
  const address = useRef<HTMLInputElement>(null);
  const slot = useRef<HTMLDivElement>(null);
  const browser = useRef<ReturnType<typeof createNativeBrowser> | null>(null);
  const current = useRef({ url, onNavigate }); current.current = { url, onNavigate };
  const visible = useSessionVisible();
  async function openSeparate() {
    const url = current.current.url; if (!normalizePreviewUrl(url)) return;
    try { await invoke("preview_open", { url, title: t("Önizleme") }); } catch { setError(t("Ayrı pencere açılamadı. Tekrar deneyebilirsin.")); }
  }
  async function openExternal() {
    const url = current.current.url; if (!normalizePreviewUrl(url)) return;
    try { await openUrl(url); } catch { setError(t("Tarayıcı açılamadı. Tekrar deneyebilirsin.")); }
  }
  function run(action: "back" | "forward" | "reload" | "menu") {
    // A history command at either bound is a no-op. Only engine navigation
    // events may start its load timer.
    if (action === "reload") setError(null);
    const rect = action === "menu" ? menuButton.current?.getBoundingClientRect() : undefined;
    const anchor = rect && { x: rect.x, y: rect.y, width: rect.width, height: rect.height };
    void browser.current?.command(action, undefined, anchor).catch(() => { setLoading(false); setError(t("Sayfa işlemi tamamlanamadı.")); });
  }
  useLayoutEffect(() => {
    const controller = createNativeBrowser(id, slot.current!, (event: BrowserEvent) => {
      if (event.kind === "create-error") { setFailed(true); setLoading(false); return; }
      if (event.url) {
        const next = normalizePreviewUrl(event.url);
        if (next) { setUrl(next); setDraft(next); current.current.url = next; current.current.onNavigate(next); }
      }
      if (event.kind === "title") setTitle(event.title ?? "");
      if (event.kind === "load" && event.loading) { setLoading(true); setError(null); }
      if ((event.kind === "load" || event.kind === "url") && event.loading === false) { setLoading(false); setError(null); }
      if (event.kind === "error") { setLoading(false); setError(t("Sayfa işlemi tamamlanamadı.")); }
      if (event.kind === "menu") {
        if (event.action === "separate") void openSeparate();
        if (event.action === "external") void openExternal();
        if (event.action === "reload") run("reload");
      }
    });
    browser.current = controller;
    return () => { browser.current = null; void controller.dispose().catch(() => {}); };
  }, [id]);
  useLayoutEffect(() => { browser.current?.update(url, active && visible); }, [url, active, visible]);
  useEffect(() => { if (active && !url) address.current?.focus(); }, [active, url]);
  useEffect(() => {
    if (!loading) return;
    const timer = setTimeout(() => { setLoading(false); setError(t("Sayfa yüklemesi tamamlanamadı. Yeniden deneyebilirsin.")); }, 20000);
    return () => clearTimeout(timer);
  }, [loading]);
  function navigate(input: string) {
    const next = normalizePreviewUrl(input);
    if (!next) { setError(t("Yalnız http ve https adresleri kullanılabilir.")); return; }
    setDraft(next); setError(null);
    if (failed) { setUrl(next); current.current.url = next; current.current.onNavigate(next); setLoading(false); return; }
    // Empty tabs create on their first address. Existing tabs navigate in-engine.
    if (url) void browser.current?.command("navigate", next).catch(() => { setLoading(false); setError(t("Gezinme başlatılamadı.")); });
    else { setUrl(next); current.current.onNavigate(next); }
  }
  return <motion.div initial={false} animate={{ opacity: active ? 1 : 0 }} transition={{ duration: reducedMotion ? 0 : .16 }} role="tabpanel" id={`browser-output-${id}`} aria-labelledby={`browser-tab-${id}`} hidden={!active} className="h-full min-h-0 flex-col ml-px" style={{ display: active ? "flex" : "none" }}>
    <div aria-label={t("Önizleme araç çubuğu")} className="flex h-11 shrink-0 items-center gap-1 border-b border-border px-2">
      <button aria-label={t("Geri")} type="button" className={buttonClass} disabled={!url || failed} onClick={() => run("back")}><ArrowLeft size={14} /></button>
      <button aria-label={t("İleri")} type="button" className={buttonClass} disabled={!url || failed} onClick={() => run("forward")}><ArrowRight size={14} /></button>
      <button aria-label={t("Yeniden yükle")} type="button" className={buttonClass} disabled={!url || failed} onClick={() => run("reload")}><RotateCw size={14} /></button>
      <input ref={address} aria-label={t("Önizleme adresi")} type="text" autoComplete="off" spellCheck={false}
        placeholder={t("Adres gir…")} value={draft} onChange={(event) => setDraft(event.target.value)} onFocus={(event) => event.target.select()}
        onKeyDown={(event) => { if (event.key === "Enter") { event.preventDefault(); navigate(draft); } }}
        className="mx-1 h-[30px] min-w-0 flex-1 rounded-lg bg-card px-3 text-center text-[12px] text-muted-foreground outline-none focus:ring-1 focus:ring-ring" />
      <button ref={menuButton} aria-label={t("Önizleme menüsü")} type="button" className={buttonClass} disabled={!url || failed} onClick={() => run("menu")}><MoreHorizontal size={16} /></button>
    </div>
    {error && <p role="alert" className="shrink-0 px-4 py-2 text-[12px] text-error">{error}</p>}
    <div ref={slot} title={title || undefined} className="relative min-h-0 flex-1" aria-busy={loading}>
      {!url && <p className="p-5 text-[12px] text-muted-foreground">{t("Önizlemek için bir web adresi gir.")}</p>}
      {loading && !failed && <p role="status" className="absolute p-5 text-[12px] text-muted-foreground">{t("Yükleniyor…")}</p>}
      {failed && <div role="status" className="flex h-full flex-col items-center justify-center gap-3 p-5 text-center text-[12px] text-muted-foreground">
        <p>{t("Gömülü tarayıcı açılamadı.")}</p>
        <div className="flex flex-wrap justify-center gap-2">
          <button aria-label={t("Ayrı pencerede aç")} type="button" className="rounded-md bg-accent px-3 py-2 text-foreground" onClick={() => { void openSeparate(); }}>{t("Ayrı pencerede aç")}</button>
          <button aria-label={t("Tarayıcıda aç")} type="button" className="rounded-md bg-accent px-3 py-2 text-foreground" onClick={() => { void openExternal(); }}>{t("Tarayıcıda aç")}</button>
        </div>
      </div>}
    </div>
  </motion.div>;
}
