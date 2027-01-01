import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { encode } from "uqr";
import { ConfirmDialog } from "@/components/app/confirm-dialog";
import { SettingNote, SettingRow, SettingSelect, SettingsSection } from "@/components/app/settings-controls";
import { Button } from "@/components/ui/button";
import { serverHost, type ServerView } from "@/lib/connection-client";
import { ENROLLMENT_TTL_MS, countdownLabel, deviceErrorMessage } from "@/lib/devices-api";
import { phoneLinkApi, type PhoneLinkStatus } from "@/lib/phone-link-api";
import { t } from "@amadeus/chat-core/i18n";

// The state line follows the link while this page is open; a phone may also pair at any moment while its code is live.
const POLL_MS = 4000;

const stateLabel = (state: PhoneLinkStatus["state"]) => state === "online" ? t("Açık · telefonun bu bilgisayara ulaşabilir")
  : state === "refused" ? t("Sunucu bu bilgisayarı artık tanımıyor. Kapatıp yeniden aç.")
    : state === "outdated" ? t("Sunucu bunun için eski. Güncellenince kendiliğinden bağlanır.")
      : t("Sunucuya bağlanıyor…");

// Black on white in both themes: cameras read it that way.
function QrCode({ text }: { text: string }) {
  const { size, path } = useMemo(() => {
    const code = encode(text, { ecc: "M", border: 4 });
    return {
      size: code.size,
      path: code.data.flatMap((row, y) => row.flatMap((dark, x) => dark ? [`M${x} ${y}h1v1h-1z`] : [])).join(""),
    };
  }, [text]);
  return <svg aria-label={t("Eşleştirme karekodu")} className="size-[220px] shrink-0 rounded-lg bg-white" data-phone-link-qr="" role="img" shapeRendering="crispEdges" viewBox={`0 0 ${size} ${size}`}>
    <path d={path} fill="#000" />
  </svg>;
}

function PairPhone() {
  const [pairing, setPairing] = useState<{ link: string; endsAt: number } | null>(null);
  const [now, setNow] = useState(() => Date.now());
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [copied, setCopied] = useState<"yes" | "failed" | null>(null);
  const remaining = pairing ? pairing.endsAt - now : 0;
  const open = pairing !== null && remaining > 0;
  useEffect(() => {
    if (!open) return;
    const clock = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(clock);
  }, [open]);
  const create = async () => {
    setBusy(true); setError(null); setCopied(null);
    try {
      const { link } = await phoneLinkApi.createPairing();
      const received = Date.now();
      setNow(received);
      setPairing({ link, endsAt: received + ENROLLMENT_TTL_MS });
    } catch (failure) {
      setError(deviceErrorMessage(failure, t("Karekod oluşturulamadı. Yeniden dene.")));
    }
    setBusy(false);
  };
  const copy = () => {
    if (!pairing || !navigator.clipboard) { setCopied("failed"); return; }
    void navigator.clipboard.writeText(pairing.link).then(() => setCopied("yes"), () => setCopied("failed"));
  };
  return <div className="px-4 py-3">
    {open && <div className="mb-3 flex items-start gap-5">
      <QrCode text={pairing.link} />
      <div className="min-w-0 text-[13px] leading-[18px] text-muted-foreground">
        <p>{t("Telefonunun kamerasıyla okut ve çıkan bağlantıyı Amadeus'ta aç. Telefon önce aynı sunucuya bağlanmış olmalı.")}</p>
        <p className="mt-2">{t("Bu kodu kimseyle paylaşma: okutan telefon bu bilgisayara ulaşır. Tek kullanımlıktır.")}</p>
        <p className="mt-2" role="timer">{t("Kalan süre {countdownLabel}", { countdownLabel: countdownLabel(remaining) })}</p>
        <Button className="mt-2 text-[13px]" onClick={copy} variant="settings">{copied === "yes" ? t("Kopyalandı") : t("Bağlantıyı kopyala")}</Button>
        {copied === "failed" && <p className="mt-1 text-error" role="alert">{t("Kopyalanamadı")}</p>}
      </div>
    </div>}
    {pairing && !open && <p className="mb-3 text-[13px] leading-4 text-muted-foreground" role="status">{t("Kodun süresi doldu.")}</p>}
    {error && <p className="mb-3 text-[13px] leading-4 text-error" role="alert">{error}</p>}
    <Button className="text-[13px]" disabled={busy} onClick={() => { void create(); }} variant="settings">
      {pairing ? t("Yeni kod oluştur") : t("Telefon ekle")}
    </Button>
  </div>;
}

/** Lets a phone use this computer from anywhere, through a server the person is signed in to. Off until turned on. */
export function SettingsPhoneLink({ servers, onDevicesChanged }: { servers: ServerView[]; onDevicesChanged: () => void }) {
  const [status, setStatus] = useState<PhoneLinkStatus | null>(null);
  const [picked, setPicked] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [closing, setClosing] = useState(false);
  // Counts the changes made here, so an older read cannot put back the state from before one.
  const changes = useRef(0);
  const load = useCallback(async () => {
    const asked = changes.current;
    try {
      const next = await phoneLinkApi.status();
      if (changes.current === asked) setStatus(next);
    } catch { /* The page's own device list shows a server that is away. */ }
  }, []);
  useEffect(() => {
    void load();
    const timer = window.setInterval(() => { void load(); }, POLL_MS);
    return () => window.clearInterval(timer);
  }, [load]);
  // A phone that paired (or was revoked) ends the code on the screen and is in the page's own list above.
  const phones = status?.phones.map((phone) => phone.device_id).join() ?? null;
  const before = useRef(phones);
  useEffect(() => {
    if (before.current !== null && before.current !== phones) onDevicesChanged();
    before.current = phones;
  }, [phones, onDevicesChanged]);
  if (!status) return null;
  const server = servers.find((item) => item.id === picked) ?? servers[0];
  const change = async (run: () => Promise<PhoneLinkStatus>, failed: string) => {
    changes.current += 1;
    setBusy(true); setError(null);
    try {
      const next = await run();
      changes.current += 1;
      setStatus(next); setClosing(false);
    } catch (failure) { setError(deviceErrorMessage(failure, failed)); }
    setBusy(false);
  };
  return <SettingsSection headingId="phone-link-heading" title={t("Bu bilgisayara telefondan ulaş")}
    description={t("Telefonun, nerede olursa olsun bu bilgisayardaki sohbetleri açar ve sürdürür. Aradaki sunucu yalnız şifreli veri taşır, içeriği okuyamaz. Bilgisayar açık olmalı.")}>
    {status.enabled
      ? <>
        <SettingRow title={serverHost(status.server_url ?? "")} description={<span role="status">{stateLabel(status.state)}</span>}>
          <Button className="text-[13px]" onClick={() => { setError(null); setClosing(true); }} variant="settings">{t("Bağlantıyı durdur")}</Button>
        </SettingRow>
        {status.state !== "refused" && status.state !== "outdated" && <PairPhone key={phones} />}
      </>
      : server
        ? <SettingRow title={servers.length > 1
          ? <SettingSelect label={t("Aradaki sunucu")} value={server.id} onChange={setPicked}>
            {servers.map((item) => <option key={item.id} value={item.id}>{item.name} ({serverHost(item.url)})</option>)}
          </SettingSelect>
          : serverHost(server.url)} description={t("Kapalı")}>
          <Button className="text-[13px]" disabled={busy}
            onClick={() => { void change(() => phoneLinkApi.turnOn(server), t("Telefon bağlantısı açılamadı. Yeniden dene.")); }} variant="settings">{t("Telefon bağlantısını aç")}</Button>
        </SettingRow>
        : <SettingNote>{t("Önce bir sunucu ekleyip giriş yap (Ayarlar > Sunucular).")}</SettingNote>}
    {error && !closing && <p className="px-4 py-3 text-[13px] leading-4 text-error" role="alert">{error}</p>}
    <ConfirmDialog busy={busy} confirmLabel={t("Bağlantıyı durdur")} error={error} open={closing} title={t("Telefon bağlantısı kapatılsın mı?")}
      description={t("Eşleşmiş telefonlar bu bilgisayara hemen ulaşamaz olur. Yeniden açarsan telefonları yeniden eşleştirmen gerekir. Sohbetlerine bir şey olmaz.")}
      onConfirm={() => { void change(() => phoneLinkApi.turnOff(), t("Telefon bağlantısı kapatılamadı. Yeniden dene.")); }}
      onOpenChange={(next) => { if (!next) { setClosing(false); setError(null); } }} />
  </SettingsSection>;
}
