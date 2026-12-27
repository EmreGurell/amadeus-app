import { invoke } from "@tauri-apps/api/core";
import { useEffect, useState } from "react";
import { initialVoiceDictationSupport } from "@/lib/dictation-state.mjs";

export function isTauriRuntime(): boolean {
  return typeof window !== "undefined" && "__TAURI_INTERNALS__" in window;
}

export function useVoiceDictationSupported(enabled = true): boolean | null {
  const [supported, setSupported] = useState<boolean | null>(() => initialVoiceDictationSupport(isTauriRuntime()));

  useEffect(() => {
    if (!enabled || !isTauriRuntime()) return;

    let mounted = true;
    void invoke<boolean>("voice_dictation_supported")
      .then((available) => {
        if (mounted) setSupported(available);
      })
      .catch((supportError: unknown) => {
        console.error("Dikte desteği denetlenemedi:", supportError);
        if (mounted) setSupported(false);
      });

    return () => {
      mounted = false;
    };
  }, [enabled]);

  return enabled ? supported : false;
}
