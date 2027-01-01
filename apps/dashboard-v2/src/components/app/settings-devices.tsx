import { useCallback, useEffect, useRef, useState, type FormEvent } from "react";
import { SettingSelect, SettingNote, SettingsPage, SettingsSection } from "@/components/app/settings-controls";
import { ConfirmDialog } from "@/components/app/confirm-dialog";
import { SettingsPhoneLink } from "@/components/app/settings-phone-link";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { LOCAL_ENV, serverHost, useServers } from "@/lib/connection-client";
import {
  ENROLLMENT_TTL_MS, countdownLabel, deviceErrorMessage, devicesApi, lastSeenLabel, platformLabel,
  type DeviceEnrollment, type PairedDevice,
} from "@/lib/devices-api";
import { t } from "@amadeus/chat-core/i18n";

function DeviceRow({ device, onRename, onRevoke }: {
  device: PairedDevice;
  onRename: (device: PairedDevice, name: string) => Promise<string | null>;
  onRevoke: (device: PairedDevice) => void;
}) {
  const [editing, setEditing] = useState(false);
  const [name, setName] = useState(device.name);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const submit = async (event: FormEvent) => {
    event.preventDefault();
    const trimmed = name.trim();
    if (!trimmed || busy) return;
    if (trimmed === device.name) { setEditing(false); return; }
    setBusy(true); setError(null);
    const failure = await onRename(device, trimmed);
    setBusy(false);
    if (failure) setError(failure); else setEditing(false);
  };
  return <li className="flex min-h-[56px] items-center justify-between gap-6 px-4 py-3">
    <div className="min-w-0 flex-1">
      {editing
        ? <form className="flex items-center gap-2" onSubmit={(event) => { void submit(event); }}>
          <Input aria-label={t("Cihaz adı")} autoFocus className="h-8 text-[13px]" maxLength={80} value={name} onChange={(event) => setName(event.target.value)}
            onKeyDown={(event) => { if (event.key === "Escape") { event.stopPropagation(); setEditing(false); setName(device.name); setError(null); } }} />
          <Button className="h-8 text-[13px]" disabled={busy || !name.trim()} type="submit" variant="settings">{t("Kaydet")}</Button>
        </form>
        : <div className="truncate text-[13px] leading-4 text-foreground">{device.name}</div>}
      <p className="mt-0.5 text-[12px] leading-4 text-muted-foreground">{platformLabel(device.platform)} · {lastSeenLabel(device.last_seen_at)}</p>
      {error && <p className="mt-1 text-[12px] leading-4 text-error" role="alert">{error}</p>}
    </div>
    {!editing && <div className="flex shrink-0 gap-2">
      <Button className="text-[13px]" onClick={() => { setName(device.name); setEditing(true); }} variant="settings">{t("Adı değiştir")}</Button>
      <Button className="text-[13px]" onClick={() => onRevoke(device)} variant="settings">{t("İptal et")}</Button>
    </div>}
  </li>;
}

// While a code is live a phone may pair at any moment, so the list refreshes until the code ends.
const PAIRING_POLL_MS = 4000;

function EnrollmentCode({ server, target, onPairingWindow }: { server: string | null; target: string; onPairingWindow: () => void }) {
  const [enrollment, setEnrollment] = useState<{ code: string; endsAt: number } | null>(null);
  const [now, setNow] = useState(() => Date.now());
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [copied, setCopied] = useState<"code" | "server" | "failed" | null>(null);
  useEffect(() => {
    if (!enrollment) return;
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [enrollment]);
  const remaining = enrollment ? enrollment.endsAt - now : 0;
  const expired = enrollment !== null && remaining <= 0;
  const pairingOpen = enrollment !== null && !expired;
  useEffect(() => {
    if (!pairingOpen) return;
    const timer = window.setInterval(onPairingWindow, PAIRING_POLL_MS);
    return () => window.clearInterval(timer);
  }, [pairingOpen, onPairingWindow]);
  const create = async () => {
    setBusy(true); setError(null); setCopied(null);
    try {
      const created: DeviceEnrollment = await devicesApi.createEnrollment(target === LOCAL_ENV ? undefined : target);
      const received = Date.now();
      setNow(received);
      setEnrollment({ code: created.code, endsAt: received + ENROLLMENT_TTL_MS });
    } catch (failure) {
      setError(deviceErrorMessage(failure, t("Eşleştirme kodu oluşturulamadı. Yeniden dene.")));
    }
    setBusy(false);
  };
  const copy = (kind: "code" | "server", text: string) => {
    if (!navigator.clipboard) { setCopied("failed"); return; }
    void navigator.clipboard.writeText(text).then(() => setCopied(kind), () => setCopied("failed"));
  };
  return <SettingsSection headingId="enrollment-heading" title={t("Yeni cihaz eşleştir")} description={t("Mobil uygulamada sunucu adresini ve bu kodu gir. Kod tek kullanımlıktır ve 10 dakika geçerlidir.")}>
    <div className="px-4 py-3">
      {enrollment && !expired && <div className="mb-3">
        <div aria-label={t("Eşleştirme kodu")} className="select-all font-mono text-[28px] leading-8 font-semibold tracking-[0.18em] text-foreground" data-enrollment-code="">{enrollment.code}</div>
        <p className="mt-1 text-[12px] leading-4 text-muted-foreground" role="timer">{t("Kalan süre {countdownLabel}", { countdownLabel: countdownLabel(remaining) })}</p>
        <div className="mt-2 flex items-center gap-2">
          <Button className="text-[13px]" onClick={() => copy("code", enrollment.code)} variant="settings">{copied === "code" ? t("Kopyalandı") : t("Kodu kopyala")}</Button>
        </div>
        <div className="mt-3 text-[12px] leading-4 text-muted-foreground">{t("Sunucu adresi")}</div>
        {server
          ? <div className="mt-0.5 flex items-center gap-2">
            <code className="min-w-0 truncate text-[13px] text-foreground" data-enrollment-server="">{server}</code>
            <Button className="text-[13px]" onClick={() => copy("server", server)} variant="settings">{copied === "server" ? t("Kopyalandı") : t("Kopyala")}</Button>
          </div>
          : <p className="mt-0.5 text-[12px] leading-4 text-muted-foreground">{t("Bu bilgisayarın kendi sunucusunun telefonun erişebileceği bir adresi yok. Önce telefon bağlantısını kur ya da yukarıdan bir sunucu seç (Ayarlar > Sunucular'dan eklenir).")}</p>}
        {copied === "failed" && <p className="mt-1 text-[12px] leading-4 text-error" role="alert">{t("Kopyalanamadı. Kodu elle yaz.")}</p>}
      </div>}
      {expired && <p className="mb-3 text-[13px] leading-4 text-muted-foreground" role="status">{t("Kodun süresi doldu.")}</p>}
      {error && <p className="mb-3 text-[13px] leading-4 text-error" role="alert">{error}</p>}
      <Button className="text-[13px]" disabled={busy} onClick={() => { void create(); }} variant="settings">
        {enrollment ? t("Yeni kod oluştur") : t("Eşleştirme kodu oluştur")}
      </Button>
    </div>
  </SettingsSection>;
}

export function SettingsDevices() {
  const { list } = useServers();
  const [target, setTarget] = useState(LOCAL_ENV);
  const [devices, setDevices] = useState<PairedDevice[] | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [revoking, setRevoking] = useState<PairedDevice | null>(null);
  const [revokeBusy, setRevokeBusy] = useState(false);
  const [revokeError, setRevokeError] = useState<string | null>(null);
  const live = useRef(true);
  const targetRef = useRef(target);
  targetRef.current = target;
  const apiTarget = target === LOCAL_ENV ? undefined : target;
  const saved = list?.servers.find((item) => item.id === target) ?? null;
  const [ownAddress, setOwnAddress] = useState<string | null>(null);
  useEffect(() => {
    let current = true;
    void devicesApi.phoneAddress().then((url) => { if (current) setOwnAddress(url); });
    return () => { current = false; };
  }, []);
  const server = target === LOCAL_ENV ? ownAddress : saved?.url ?? null;
  const load = useCallback(async () => {
    const asked = targetRef.current;
    try {
      const rows = await devicesApi.list(asked === LOCAL_ENV ? undefined : asked);
      if (live.current && targetRef.current === asked) { setDevices(rows); setLoadError(null); }
    } catch (failure) {
      if (live.current && targetRef.current === asked) setLoadError(deviceErrorMessage(failure, t("Cihazlar yüklenemedi. Yeniden dene.")));
    }
  }, []);
  useEffect(() => {
    live.current = true;
    setDevices(null); setLoadError(null);
    void load();
    return () => { live.current = false; };
  }, [load, target]);
  const rename = async (device: PairedDevice, name: string): Promise<string | null> => {
    try {
      const updated = await devicesApi.rename(device.id, name, apiTarget);
      if (live.current) setDevices((current) => current?.map((item) => item.id === device.id ? { ...item, name: updated.name } : item) ?? current);
      return null;
    } catch (failure) {
      return deviceErrorMessage(failure, t("Ad değiştirilemedi. Yeniden dene."));
    }
  };
  const revoke = async () => {
    if (!revoking) return;
    setRevokeBusy(true); setRevokeError(null);
    try {
      await devicesApi.revoke(revoking.id, apiTarget);
      if (live.current) { setDevices((current) => current?.filter((item) => item.id !== revoking.id) ?? current); setRevoking(null); }
    } catch (failure) {
      if (live.current) setRevokeError(deviceErrorMessage(failure, t("Cihaz iptal edilemedi. Yeniden dene.")));
    }
    if (live.current) setRevokeBusy(false);
  };
  const signedIn = list?.servers.filter((item) => item.signed_in) ?? [];
  return <SettingsPage title={t("Cihazlar")} description={t("Amadeus'a bağlanan telefon ve tabletlerin.")}>
    {signedIn.length > 0 && <label className="mt-3 flex items-center gap-2 text-[13px] text-muted-foreground">{t("Sunucu")}
      <SettingSelect label={t("Cihazların sunucusu")} value={target} onChange={setTarget}>
        <option value={LOCAL_ENV}>{t("Bu bilgisayar")}</option>
        {signedIn.map((item) => <option key={item.id} value={item.id}>{item.name} ({serverHost(item.url)})</option>)}
      </SettingSelect></label>}
    <SettingsSection headingId="devices-heading" title={t("Eşleşmiş cihazlar")}>
      {loadError && <div className="px-4 py-3"><p className="text-[13px] leading-4 text-error" role="alert">{loadError}</p>
        <Button className="mt-2 text-[13px]" onClick={() => { void load(); }} variant="settings">{t("Yeniden dene")}</Button></div>}
      {!loadError && devices === null && <div role="status"><SettingNote>{t("Yükleniyor…")}</SettingNote></div>}
      {devices !== null && devices.length === 0 && <SettingNote>{t("Henüz eşleşmiş cihaz yok.")}</SettingNote>}
      {devices !== null && devices.length > 0 && <ul className="divide-y divide-settings-row-divider">
        {devices.map((device) => <DeviceRow device={device} key={device.id} onRename={rename} onRevoke={(item) => { setRevokeError(null); setRevoking(item); }} />)}
      </ul>}
    </SettingsSection>
    {target === LOCAL_ENV && <SettingsPhoneLink onDevicesChanged={load} servers={signedIn} />}
    <EnrollmentCode key={target} onPairingWindow={load} server={server} target={target} />
    <ConfirmDialog busy={revokeBusy} confirmLabel={t("İptal et")} description={revoking ? t("\"{revokingName}\" artık Amadeus'a erişemez. Bu işlem hemen geçerli olur; cihazı yeniden kullanmak için yeniden eşleştirmen gerekir.", { revokingName: revoking.name }) : ""}
      error={revokeError} onConfirm={() => { void revoke(); }} onOpenChange={(open) => { if (!open) setRevoking(null); }} open={revoking !== null} title={t("Cihaz eşleşmesi iptal edilsin mi?")} />
  </SettingsPage>;
}
