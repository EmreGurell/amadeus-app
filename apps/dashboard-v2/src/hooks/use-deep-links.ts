import { useEffect } from "react";
import type { Route } from "@/app-route-history";
import type { ConfirmOptions } from "@/components/app/confirm-dialog";
import { knownServers, refreshServers } from "@/lib/connection-client";
import { DEEP_LINK_EVENT, resolveDeepLink } from "@/lib/deep-link";
import { t } from "@amadeus/chat-core/i18n";

const UNKNOWN_SERVER: ConfirmOptions = {
  title: t("Sunucu kayıtlı değil"),
  description: t("Bu bağlantı, bu bilgisayarda kayıtlı olmayan bir sunucudaki sohbete gidiyor. Sunucuyu Ayarlar > Sunucular'dan ekleyip giriş yaptıktan sonra bağlantıyı yeniden aç."),
  confirmLabel: t("Tamam"), cancelLabel: t("Kapat"), destructive: false,
};

// Links that arrive from outside (see dispatchDeepLink) open the chat they name; one that names a server this
// Mac has not saved gets a plain notice instead of a guess.
export function useDeepLinks(navigate: (route: Route) => unknown, notify: (options: ConfirmOptions) => unknown): void {
  useEffect(() => {
    const onLink = (event: Event) => {
      const link = String((event as CustomEvent<unknown>).detail ?? "");
      void (async () => {
        let result = resolveDeepLink(link, knownServers()?.servers);
        // The saved list may simply not be loaded yet (a link that opened the app); ask once before saying no.
        if (result.kind === "unknown-server" && !knownServers()) {
          result = resolveDeepLink(link, (await refreshServers().catch(() => null))?.servers);
        }
        if (result.kind === "route") void navigate(result.route);
        else if (result.kind === "unknown-server") void notify(UNKNOWN_SERVER);
      })();
    };
    window.addEventListener(DEEP_LINK_EVENT, onLink);
    return () => window.removeEventListener(DEEP_LINK_EVENT, onLink);
  }, [navigate, notify]);
}
