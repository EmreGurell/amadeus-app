import { useCallback, useEffect, useRef, useState } from "react";
import { endpointMissing } from "@/lib/chat-goal";
import { browserLoginsErrorText, fetchBrowserLogins, type BrowserLogin } from "@/lib/browser-logins";
import { t } from "@amadeus/chat-core/i18n";

export type BrowserLoginsState =
  | { kind: "loading" }
  | { kind: "missing" } // an older gateway, or one without the browser
  | { kind: "error"; text: string }
  | { kind: "ready"; logins: BrowserLogin[] };

export function useBrowserLogins() {
  const [state, setState] = useState<BrowserLoginsState>({ kind: "loading" });
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);
  const mounted = useRef(true);
  const busy = useRef(false);
  useEffect(() => { mounted.current = true; return () => { mounted.current = false; }; }, []);

  const load = useCallback(async () => {
    try {
      const logins = await fetchBrowserLogins();
      if (mounted.current) setState({ kind: "ready", logins });
    } catch (error) {
      if (mounted.current) setState(endpointMissing(error) ? { kind: "missing" }
        : { kind: "error", text: browserLoginsErrorText(error, t("Kayıtlı girişler alınamadı.")) });
    }
  }, []);
  useEffect(() => { void load(); }, [load]);

  // One change at a time; every answer carries the whole list.
  const change = useCallback(async (request: () => Promise<BrowserLogin[]>) => {
    if (busy.current) return;
    busy.current = true;
    setSaving(true);
    setSaveError(null);
    try {
      const logins = await request();
      if (mounted.current) setState({ kind: "ready", logins });
    } catch (error) {
      if (mounted.current) setSaveError(browserLoginsErrorText(error, t("Kaydedilemedi, tekrar dene.")));
      if ((error as { status?: unknown } | null)?.status === 404) void load(); // forgotten elsewhere
    } finally {
      busy.current = false;
      if (mounted.current) setSaving(false);
    }
  }, [load]);

  return { state, saving, saveError, change, reload: load };
}
