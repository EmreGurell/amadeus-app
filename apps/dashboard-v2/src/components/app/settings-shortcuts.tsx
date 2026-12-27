import { useEffect, useState } from "react";
import { SettingsPage, SettingsSection } from "@/components/app/settings-controls";
import { Button } from "@/components/ui/button";
import { useShortcutOverrides } from "@/hooks/use-shortcuts";
import { setShortcutRecording, updateShortcutOverrides } from "@/lib/shortcut-store";
import {
  SHORTCUT_DEFINITIONS, bindingFromEvent, definitionFor, effectiveBinding, findConflicts, formatBinding, isAssignableBinding,
  withBinding, type ShortcutId,
} from "@/lib/shortcuts";
import { t } from "@amadeus/chat-core/i18n";

const GROUPS = [t("Gezinme"), t("Sohbet"), t("Görünüm")] as const;
const NEED_MODIFIER = t("Cmd, Ctrl veya Alt ile birlikte bir tuşa bas.");

// Takes over the keyboard until one usable combination arrives; Escape gives up.
function useBindingRecorder(onCapture: (binding: string) => void, onCancel: () => void, onRejected: (message: string) => void) {
  useEffect(() => {
    setShortcutRecording(true);
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.isComposing) return;
      event.preventDefault();
      event.stopImmediatePropagation();
      if (event.key === "Escape") { onCancel(); return; }
      const binding = bindingFromEvent(event);
      if (binding === null) return; // a modifier on its own: keep waiting
      if (!isAssignableBinding(binding)) { onRejected(NEED_MODIFIER); return; }
      onCapture(binding);
    };
    // Window capture runs before the dialog's own Escape handling.
    window.addEventListener("keydown", onKeyDown, true);
    return () => { window.removeEventListener("keydown", onKeyDown, true); setShortcutRecording(false); };
  }, [onCapture, onCancel, onRejected]);
}

function Recorder({ onCapture, onCancel }: { onCapture: (binding: string) => void; onCancel: () => void }) {
  const [message, setMessage] = useState<string | null>(null);
  useBindingRecorder(onCapture, onCancel, setMessage);
  return <span className="text-[12px] text-muted-foreground" role="status">{message ?? t("Tuşlara bas… (Esc: vazgeç)")}</span>;
}

export function SettingsShortcuts() {
  const overrides = useShortcutOverrides();
  const [recordingId, setRecordingId] = useState<ShortcutId | null>(null);
  const [saveFailed, setSaveFailed] = useState(false);
  const conflicts = findConflicts(overrides);
  const apply = (next: typeof overrides) => { setSaveFailed(!updateShortcutOverrides(next)); };
  return <SettingsPage title={t("Kısayollar")} description={t("Uygulama içi kısayollar. Hızlı erişim kısayolu Genel sayfasındadır.")}>
    {saveFailed && <p className="mt-3 text-[13px] leading-4 text-error" role="alert">{t("Değişiklik kaydedilemedi; uygulama kapanınca kaybolur.")}</p>}
    {GROUPS.map((group) => <SettingsSection key={group} title={group}>
      <ul className="divide-y divide-settings-row-divider">
        {SHORTCUT_DEFINITIONS.filter((definition) => definition.group === group).map((definition) => {
          const binding = effectiveBinding(definition.id, overrides);
          const changed = Object.prototype.hasOwnProperty.call(overrides, definition.id);
          const clash = (conflicts.get(definition.id) ?? []).map((id) => definitionFor(id).label);
          const recording = recordingId === definition.id;
          return <li className="group flex min-h-[52px] items-center justify-between gap-6 px-4 py-2" key={definition.id}>
            <div className="min-w-0 flex-1">
              <div className="text-[14px] leading-5 text-foreground">{definition.label}</div>
              {clash.length > 0 && <p className="text-[12px] leading-4 text-error" role="alert">{t("{clash} ile aynı tuş; ikisinden yalnız biri çalışır.", { clash: clash.join(", ") })}</p>}
              {definition.defaultAliases && !changed && <p className="text-[12px] leading-4 text-muted-foreground">{t("Şunlar da çalışır: {defaultAliases}", { defaultAliases: definition.defaultAliases.map(formatBinding).join(", ") })}</p>}
            </div>
            <div className="flex shrink-0 items-center gap-2">
              {binding !== null && !recording && <Button aria-label={t("{definitionLabel} kısayolunu kapat", { definitionLabel: definition.label })} className="text-[13px] text-muted-foreground opacity-0 group-hover:opacity-100 focus-visible:opacity-100" onClick={() => apply(withBinding(overrides, definition.id, null))} variant="ghost">{t("Kapat")}</Button>}
              {changed && !recording && <Button className="text-[13px]" onClick={() => apply(withBinding(overrides, definition.id, definition.defaultBinding))} variant="settings">{t("Sıfırla")}</Button>}
              {recording
                ? <Recorder onCancel={() => setRecordingId(null)} onCapture={(captured) => { setRecordingId(null); apply(withBinding(overrides, definition.id, captured)); }} />
                : <Button aria-label={t("{definitionLabel} kısayolunu değiştir", { definitionLabel: definition.label })} className="min-w-[72px] text-[13px]" onClick={() => setRecordingId(definition.id)} variant="settings">
                  {binding === null ? t("Kapalı") : formatBinding(binding)}
                </Button>}
            </div>
          </li>;
        })}
      </ul>
    </SettingsSection>)}
  </SettingsPage>;
}
