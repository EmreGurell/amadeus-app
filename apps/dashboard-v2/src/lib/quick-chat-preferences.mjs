export const QUICK_CHAT_ENABLED_STORAGE_KEY = "amadeus.v2.quickChat.enabled";

export function readQuickChatEnabled() {
  try {
    return window.localStorage.getItem(QUICK_CHAT_ENABLED_STORAGE_KEY) !== "false";
  } catch {
    return true;
  }
}

export function writeQuickChatEnabled(enabled) {
  try {
    window.localStorage.setItem(QUICK_CHAT_ENABLED_STORAGE_KEY, String(enabled));
  } catch {
    // The native shortcut still follows the current window even if storage is unavailable.
  }
}
