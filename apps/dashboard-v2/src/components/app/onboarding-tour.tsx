import { LANGUAGES, changeLanguage, language, t } from "@/lib/i18n";
import { useEffect, useRef, useState, type ComponentType, type ReactNode } from "react";
import {
  Bot, Brain, CalendarClock, Check, Clock3, FileText, Folder, Hand, Link, MessageSquare, NotebookText, Package, ShieldCheck, Zap, type IconProps,
} from "@/components/icons";
import { BotCharacterView } from "@/components/app/bot-character-view";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import type { Route } from "@/app-route-history";
import { CHARACTER_PRESETS } from "@/lib/bot-character-presets";
import { markTourSeen, onOpenTour, tourIsDue } from "@/lib/onboarding";
import { effectiveBinding, formatBinding, type ShortcutId } from "@/lib/shortcuts";
import { useShortcutOverrides } from "@/hooks/use-shortcuts";

interface Step {
  id: string;
  title: string;
  text: ReactNode;
  points?: { icon: ComponentType<IconProps>; title: string; text: string }[];
  scene: ReactNode;
  open?: { label: string; route: Route };
}

const PANEL = "w-full rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-3 text-[12px] leading-[17px] text-foreground shadow-lg";

function SceneRow({ icon: Icon, children, note }: { icon: ComponentType<IconProps>; children: ReactNode; note?: ReactNode }) {
  return <div className="flex min-h-8 items-center gap-2.5 border-b border-[var(--customize-divider)] py-1.5 last:border-b-0">
    <Icon className="shrink-0 text-muted-foreground" size={15} />
    <span className="min-w-0 flex-1">{children}</span>
    {note && <span className="shrink-0 text-text-dim">{note}</span>}
  </div>;
}

function Characters({ size, picks }: { size: number; picks: number[] }) {
  return <div className="flex items-end justify-center gap-1">
    {picks.map((index) => CHARACTER_PRESETS[index]).filter((one) => one !== undefined).map((one) => <BotCharacterView character={one} key={one.name} label={one.name} size={size} />)}
  </div>;
}

const STEPS: Step[] = [
  {
    id: "welcome",
    title: t("Amadeus'a hoş geldin"),
    text: t("Amadeus, yapay zekâ botlarının senin bilgisayarında, senin dosyalarınla çalıştığı yerdir. Claude, Codex ve diğer hesaplarını tek pencereden kullanırsın."),
    scene: <Characters picks={[0, 1, 2]} size={104} />,
  },
  {
    id: "chat",
    title: t("Yaz, gerisini bot yapsın"),
    text: t("Ne istediğini düz cümleyle yaz. Bot dosya okuyabilir, komut çalıştırabilir, web'de gezebilir. Neyi sana soracağını yazma kutusunun altından sen seçersin."),
    points: [
      { icon: Hand, title: t("Her seferinde sor"), text: t("Bir şeyi değiştirmeden önce izin ister. Başlangıç için en güvenlisi.") },
      { icon: ShieldCheck, title: t("Benim için onayla"), text: t("Sıradan işleri sormadan yapar, riskli olanları sorar.") },
    ],
    scene: <div className={PANEL}>
      <p className="ml-auto w-fit max-w-[85%] rounded-xl bg-[var(--settings-selected)] px-3 py-2">{t("İndirilenler klasörümü toparlar mısın?")}</p>
      <p className="mt-3 px-1">{t("42 dosya buldum. Türlerine göre dört klasöre ayırmak istiyorum.")}</p>
      <div className="mt-3 rounded-lg border border-warning/40 p-2.5">
        <p className="font-medium">{t("42 dosyayı taşımak için izin gerekiyor")}</p>
        <p aria-hidden="true" className="mt-2 flex gap-2"><span className="rounded-lg bg-primary px-2.5 py-1 font-medium text-primary-foreground">{t("İzin ver")}</span><span className="rounded-lg border border-[var(--customize-border)] px-2.5 py-1">{t("Reddet")}</span></p>
      </div>
    </div>,
    open: { label: t("Sohbet başlat"), route: { page: "chat", sessionId: null } },
  },
  {
    id: "bots",
    title: t("Her iş için ayrı bir bot"),
    text: t("Bot, adı, görevi ve görünüşü olan bir çalışandır: biri yazılarına baksın, biri kod yazsın. Bir bot, işi bölmek için başka botları yardımcı olarak çağırabilir; birkaçını bir grupta da konuşturabilirsin."),
    scene: <div className="grid w-full gap-3">
      <Characters picks={[3, 4, 5]} size={76} />
      <div className={PANEL}>
        <SceneRow icon={Bot} note={t("Yazı")}>{t("Taslakları düzeltir, kısaltır")}</SceneRow>
        <SceneRow icon={Bot} note={t("Kod")}>{t("Hata arar, test yazar")}</SceneRow>
        <SceneRow icon={Bot} note={t("Araştırma")}>{t("Web'de arar, özetler")}</SceneRow>
      </div>
    </div>,
    open: { label: t("Botları aç"), route: { page: "customize", tab: "agents" } },
  },
  {
    id: "projects",
    title: t("Bir işin her şeyi tek projede"),
    text: t("Proje; bir klasörü, o iş için geçerli kuralları ve kaynakları bir arada tutar. Projede açtığın her sohbet bunları baştan bilir, her seferinde anlatmazsın."),
    scene: <div className={PANEL}>
      <p className="mb-1 flex items-center gap-2 text-[13px] font-medium"><Folder aria-hidden="true" size={15} />{t("Yaz tatili")}</p>
      <SceneRow icon={FileText} note={t("Kural")}>{t("Bütçeyi aşan öneri yapma")}</SceneRow>
      <SceneRow icon={Link} note={t("Kaynak")}>{t("Otel karşılaştırması")}</SceneRow>
      <SceneRow icon={MessageSquare} note={t("3 sohbet")}>{t("Rota, uçuşlar, yapılacaklar")}</SceneRow>
    </div>,
  },
  {
    id: "notes",
    title: t("Notlar senin, bellek botların"),
    text: t("İkisi de hatırlamaya yarar ama farklıdır."),
    points: [
      { icon: NotebookText, title: t("Notlar"), text: t("Senin yazdıkların. Bu bilgisayarda düz dosya olarak durur; botlardan aramalarını ya da eklemelerini isteyebilirsin.") },
      { icon: Brain, title: t("Bellek"), text: t("Botların senden öğrendikleri: “kısa yaz”, “raporlar cuma” gibi. Özelleştir sayfasından görür ve düzeltirsin.") },
    ],
    scene: <div className="grid w-full gap-3">
      <div className={PANEL}><p className="flex items-center gap-2 text-[13px] font-medium"><NotebookText aria-hidden="true" size={15} />{t("Bahçe")}</p><p className="mt-1.5 text-muted-foreground">{t("Fidanlar mart ayında dikilecek. Toprak sipariş edildi.")}</p></div>
      <div className={PANEL}><p className="flex items-center gap-2 text-[13px] font-medium"><Brain aria-hidden="true" size={15} />{t("Bellek")}</p><p className="mt-1.5 text-muted-foreground">{t("Kısa ve sade yanıt ister. Tarihleri gün adıyla yaz.")}</p></div>
    </div>,
    open: { label: t("Notları aç"), route: { page: "notes" } },
  },
  {
    id: "automations",
    title: t("Sen yokken de çalışsın"),
    text: t("Otomasyon, bir işi belirli saatte ya da bir şey olduğunda senin yerine yapar ve sonucu sohbete yazar. Kurmak için ne istediğini yazman yeter."),
    scene: <div className={PANEL}>
      <SceneRow icon={Clock3} note={t("Her gün 09.00")}>{t("Takvimimi özetle")}</SceneRow>
      <SceneRow icon={CalendarClock} note={t("Cuma 17.00")}>{t("Haftalık raporu hazırla")}</SceneRow>
      <SceneRow icon={Zap} note={t("E-posta gelince")}>{t("Faturaları klasöre koy")}</SceneRow>
    </div>,
    open: { label: t("Otomasyonları aç"), route: { page: "automations" } },
  },
  {
    id: "skills",
    title: t("Botlarına yeni şeyler öğret"),
    text: t("Hepsi Özelleştir sayfasındaki Mağaza'da durur."),
    points: [
      { icon: Zap, title: t("Beceri"), text: t("Bir işin nasıl yapılacağını anlatan tarif. Kendin yazarsın ya da mağazadan alırsın.") },
      { icon: Link, title: t("Bağlantı"), text: t("Botun posta ya da takvim gibi başka bir uygulamaya ulaşması.") },
      { icon: Package, title: t("Eklenti"), text: t("Başkalarının hazırladığı beceri paketleri. Kurmadan önce içini görürsün.") },
    ],
    scene: <div className={PANEL}>
      <SceneRow icon={Package} note={<span className="inline-flex items-center gap-1 text-success"><Check aria-hidden="true" size={12} />{t("Kurulu")}</span>}>{t("Belge becerileri")}</SceneRow>
      <SceneRow icon={Link} note={t("Bağlı")}>{t("Gmail")}</SceneRow>
      <SceneRow icon={Zap} note={t("Kendi yazdığım")}>{t("Haftalık rapor biçimi")}</SceneRow>
    </div>,
    open: { label: t("Mağazayı aç"), route: { page: "customize", tab: "store" } },
  },
];

const KEYS: { id: ShortcutId; label: string }[] = [
  { id: "new-chat", label: t("Yeni sohbet") },
  { id: "search", label: t("Her şeyi ara") },
  { id: "shortcut-help", label: t("Bütün kısayollar") },
];

function LanguageChoice() {
  return <div className="mt-5">
    <p className="text-[13px] font-medium text-foreground" id="tour-language">{t("Dil / Language")}</p>
    <div aria-labelledby="tour-language" className="mt-2 flex gap-2" role="radiogroup">
      {LANGUAGES.map((one) => <button aria-checked={language() === one.id} className="h-9 rounded-lg border border-[var(--customize-border)] px-4 text-[13px] font-medium text-foreground hover:bg-[var(--settings-selected)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring aria-checked:border-foreground aria-checked:bg-[var(--settings-selected)]"
        key={one.id} onClick={() => changeLanguage(one.id)} role="radio" type="button">{one.label}</button>)}
    </div>
  </div>;
}

function Shortcuts() {
  const overrides = useShortcutOverrides();
  const rows = KEYS.map((key) => ({ ...key, binding: effectiveBinding(key.id, overrides) })).filter((key) => key.binding !== null);
  if (rows.length === 0) return null;
  return <ul className="mt-5 flex flex-wrap gap-x-5 gap-y-2 text-[12px] text-muted-foreground">
    {rows.map((key) => <li className="flex items-center gap-2" key={key.id}><kbd className="rounded-sm border border-[var(--customize-border)] px-1.5 py-0.5 font-sans text-foreground">{formatBinding(key.binding!)}</kbd>{key.label}</li>)}
  </ul>;
}

export function OnboardingTour({ onOpen, notes }: { onOpen: (route: Route) => void; notes: boolean }) {
  const [open, setOpen] = useState(tourIsDue);
  const [at, setAt] = useState(0);
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => onOpenTour(() => { setAt(0); setOpen(true); }), []);
  // The new step's title, so a screen reader reads it.
  useEffect(() => { heading.current?.focus(); }, [at]);
  const step = STEPS[at]!;
  const last = at === STEPS.length - 1;
  const close = () => { markTourSeen(); setOpen(false); };
  const go = (next: number) => setAt(next);
  const target = step.open?.route.page === "notes" && !notes ? undefined : step.open;

  return <Dialog onOpenChange={(next) => { if (!next) close(); }} open={open}>
    <DialogContent className="grid h-[min(500px,calc(100dvh-48px))] w-[min(860px,calc(100vw-48px))] max-w-none grid-cols-[minmax(0,1fr)_minmax(0,0.82fr)] gap-0 overflow-hidden rounded-2xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-0 text-foreground shadow-2xl ring-0 outline-none sm:max-w-none"
      data-tour="" onOpenAutoFocus={(event) => { event.preventDefault(); heading.current?.focus(); }} showCloseButton={false}>
      <div className="flex min-h-0 flex-col px-8 pt-8 pb-6">
        <div className="min-h-0 flex-1 overflow-y-auto pr-1" key={step.id}>
          <DialogTitle className="text-balance text-[24px] font-semibold leading-[30px] tracking-tight outline-none" ref={heading} tabIndex={-1}>{step.title}</DialogTitle>
          <DialogDescription className="mt-3 text-[14px] leading-[21px] text-muted-foreground">{step.text}</DialogDescription>
          {step.points && <ul className="mt-5 grid gap-4">
            {step.points.map(({ icon: Icon, title, text }) => <li className="flex gap-3" key={title}>
              <Icon aria-hidden="true" className="mt-0.5 shrink-0 text-foreground" size={17} />
              <div className="min-w-0"><p className="text-[14px] font-medium leading-5">{title}</p><p className="mt-0.5 text-[13px] leading-[19px] text-muted-foreground">{text}</p></div>
            </li>)}
          </ul>}
          {at === 0 && <LanguageChoice />}
          {target && <button className="mt-5 text-[13px] font-medium text-foreground underline decoration-text-dim underline-offset-4 hover:decoration-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring" onClick={() => { close(); onOpen(target.route); }} type="button">{target.label}</button>}
          {last && <Shortcuts />}
        </div>
        <div className="mt-5 flex shrink-0 items-center gap-2">
          <button className="h-9 rounded-lg bg-primary px-5 text-[13px] font-semibold text-primary-foreground hover:opacity-90 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring" onClick={() => last ? close() : go(at + 1)} type="button">{last ? t("Başla") : t("Devam")}</button>
          {at > 0 && <button className="h-9 rounded-lg px-3 text-[13px] font-medium text-muted-foreground hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring" onClick={() => go(at - 1)} type="button">{t("Geri")}</button>}
          <span className="ml-auto text-[12px] tabular-nums text-text-dim">{at + 1} / {STEPS.length}</span>
          {!last && <button className="h-9 rounded-lg px-3 text-[13px] font-medium text-muted-foreground hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring" onClick={close} type="button">{t("Atla")}</button>}
        </div>
      </div>
      <div aria-hidden="true" className="flex min-h-0 items-center justify-center overflow-hidden border-l border-[var(--customize-divider)] bg-[var(--customize-input)] p-7" inert>{step.scene}</div>
    </DialogContent>
  </Dialog>;
}
