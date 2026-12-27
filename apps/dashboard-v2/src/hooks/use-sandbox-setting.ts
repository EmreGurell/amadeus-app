import { useCallback, useEffect, useRef, useState } from "react";
import { fetchSandboxSetting, saveSandboxMode, sandboxSaveErrorText, type SandboxMode, type SandboxSetting } from "@/lib/sandbox-setting";

export type SandboxState =
  | { kind: "loading" }
  | { kind: "missing" }
  | { kind: "error" }
  | { kind: "ready"; value: SandboxSetting };

export function useSandboxSetting() {
  const [state, setState] = useState<SandboxState>({ kind: "loading" });
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);
  const mounted = useRef(true);
  const busy = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  const load = useCallback(async () => {
    setState({ kind: "loading" });
    try {
      const value = await fetchSandboxSetting();
      if (mounted.current) setState({ kind: "ready", value });
    } catch (error) {
      // A gateway that predates the setting has no endpoint.
      const missing = (error as { status?: number }).status === 404;
      if (mounted.current) setState(missing ? { kind: "missing" } : { kind: "error" });
    }
  }, []);
  useEffect(() => { void load(); }, [load]);

  const choose = useCallback(async (mode: SandboxMode) => {
    // One save at a time: the choices are locked while it runs, and a click that slips through is dropped.
    if (busy.current) return;
    busy.current = true;
    setSaving(true);
    setSaveError(null);
    try {
      const value = await saveSandboxMode(mode);
      if (mounted.current) setState({ kind: "ready", value });
    } catch (error) {
      if (mounted.current) setSaveError(sandboxSaveErrorText(error));
    } finally {
      busy.current = false;
      if (mounted.current) setSaving(false);
    }
  }, []);

  return { state, saving, saveError, choose, reload: load };
}
