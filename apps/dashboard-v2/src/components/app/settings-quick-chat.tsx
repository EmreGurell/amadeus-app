import { invoke } from "@tauri-apps/api/core";
import { useCallback, useEffect, useState } from "react";
import { SettingRow } from "@/components/app/settings-controls";
import { Switch } from "@/components/ui/switch";
import { readQuickChatEnabled, writeQuickChatEnabled } from "@/lib/quick-chat-preferences.mjs";
import { formatBinding } from "@/lib/shortcuts";
import { t } from "@amadeus/chat-core/i18n";

interface QuickChatShortcutStatus {
  enabled: boolean;
  registered: boolean;
  error: string | null;
}

function useQuickChatShortcut() {
  const [enabled, setEnabled] = useState(readQuickChatEnabled);
  const [status, setStatus] = useState<QuickChatShortcutStatus | null>(null);
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    let active = true;
    void invoke<QuickChatShortcutStatus>("quick_chat_status")
      .then((result) => { if (active) setStatus(result); })
      .catch(() => {
        if (active) setStatus({ enabled, registered: false, error: t("Kısayol durumu alınamadı") });
      });
    return () => { active = false; };
  }, []);

  const changeEnabled = useCallback(async (nextEnabled: boolean) => {
    setEnabled(nextEnabled);
    writeQuickChatEnabled(nextEnabled);
    setSaving(true);
    try {
      const result = await invoke<QuickChatShortcutStatus>("quick_chat_set_enabled", { enabled: nextEnabled });
      setStatus(result);
    } catch {
      setStatus({ enabled: nextEnabled, registered: false, error: t("Kısayol kaydedilemedi") });
    } finally {
      setSaving(false);
    }
  }, []);
  return { enabled, status, saving, changeEnabled };
}

export function SettingsQuickChat() {
  const shortcut = useQuickChatShortcut();

  return (
    <SettingRow title={t("Hızlı erişim kısayolu")} description={<>
      {t("Her yerden Amadeus'a hızlı mesaj gönder: {binding}", { binding: formatBinding(t("Alt+Space")) })}
      {shortcut.status?.error && <span className="mt-1 block text-error" role="alert">{shortcut.status.error}</span>}
    </>}>
      <Switch aria-label={t("Hızlı erişim kısayolu")} checked={shortcut.enabled} disabled={shortcut.saving}
        onCheckedChange={(value) => { void shortcut.changeEnabled(value); }} />
    </SettingRow>
  );
}
