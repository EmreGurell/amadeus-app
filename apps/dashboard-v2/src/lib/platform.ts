import { t } from "@amadeus/chat-core/i18n";
// What the app's keys and wording follow: a Mac's Command key, or Ctrl everywhere else.
// Anything that does not say Windows or X11 counts as a Mac, the only system the app shipped on first.
export function isWindows(): boolean {
  return typeof navigator !== "undefined" && (/^Win/.test(navigator.platform) || navigator.userAgent.includes("Windows"));
}

export function usesCommandKey(): boolean {
  return !isWindows() && !(typeof navigator !== "undefined" && navigator.userAgent.includes("X11"));
}

// This computer, as the interface names it.
export function thisComputer(): string {
  return usesCommandKey() ? "Mac" : t("bilgisayar");
}
