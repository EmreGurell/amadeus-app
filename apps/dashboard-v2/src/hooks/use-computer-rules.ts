import { useCallback, useEffect, useRef, useState } from "react";
import { browserLoginsErrorText } from "@/lib/browser-logins";
import { endpointMissing } from "@/lib/chat-goal";
import { fetchComputerApps, fetchComputerRules, type ComputerApp, type ComputerRules } from "@/lib/computer-rules";
import { t } from "@amadeus/chat-core/i18n";

export type ComputerRulesState =
  | { kind: "loading" }
  | { kind: "missing" } // an older gateway, or one without the computer
  | { kind: "error"; text: string }
  | { kind: "ready"; rules: ComputerRules };

export function useComputerRules() {
  const [state, setState] = useState<ComputerRulesState>({ kind: "loading" });
  const [apps, setApps] = useState<ComputerApp[]>([]);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);
  const mounted = useRef(true);
  const busy = useRef(false);
  useEffect(() => { mounted.current = true; return () => { mounted.current = false; }; }, []);

  const load = useCallback(async () => {
    try {
      const rules = await fetchComputerRules();
      if (mounted.current) setState({ kind: "ready", rules });
    } catch (error) {
      if (mounted.current) setState(endpointMissing(error) ? { kind: "missing" }
        : { kind: "error", text: browserLoginsErrorText(error, t("Bilgisayar kuralları alınamadı.")) });
      return;
    }
    try {
      const found = await fetchComputerApps();
      if (mounted.current) setApps(found);
    } catch (error) {
      if (mounted.current) setSaveError(browserLoginsErrorText(error, t("Uygulama listesi alınamadı.")));
    }
  }, []);
  useEffect(() => { void load(); }, [load]);

  // One change at a time; every answer carries all the rules. True when it was saved.
  const change = useCallback(async (request: () => Promise<ComputerRules>): Promise<boolean> => {
    if (busy.current) return false;
    busy.current = true;
    setSaving(true);
    setSaveError(null);
    try {
      const rules = await request();
      if (mounted.current) setState({ kind: "ready", rules });
      return true;
    } catch (error) {
      if (mounted.current) setSaveError(browserLoginsErrorText(error, t("Kaydedilemedi, tekrar dene.")));
      return false;
    } finally {
      busy.current = false;
      if (mounted.current) setSaving(false);
    }
  }, []);

  return { state, apps, saving, saveError, change, reload: load };
}
