import { DetachedChatWindow } from "./components/app/detached-chat-window";
import React from "react";
import ReactDOM from "react-dom/client";
import App from "./App";
import { QuickChatAuthBoundary } from "./components/app/quick-chat-auth-boundary";
import { AuthBoundary } from "./components/app/auth-boundary";
import { GatewayCompatGate } from "./components/app/gateway-compat-gate";
import { StorageAccessNotice } from "./components/app/storage-access-notice";
import { AppErrorBoundary } from "./components/app/app-error-boundary";
import { ConfirmProvider } from "./components/app/confirm-dialog";
import { QuickChatWindow } from "./components/app/quick-chat-window";
import { installDesktopBridge } from "./lib/desktop-bridge";
import { WindowControls } from "./components/app/window-controls";
import { isWindows } from "./lib/platform";
import { applyChatTransparency } from "./lib/chat-background";
import { applyGeneralDisplayPreferences } from "./lib/general-preferences";
import { watchWaitingChats } from "./lib/chat-approval-alerts";
import { LANGUAGE_KEY } from "./lib/i18n";
import { offerTour } from "./lib/onboarding";
import { installWindowVisibility } from "./lib/window-visibility";

window.addEventListener("error", (event) => {
  console.error("[window:error] Uncaught browser error:", event.error ?? event.message, event);
});

window.addEventListener("unhandledrejection", (event) => {
  console.error("[window:unhandledrejection] Unhandled promise rejection:", event.reason, event);
});

// Keep the first sidebar control clear of native traffic lights positioned at x=18 in tauri.conf.json.
const MACOS_TRAFFIC_LIGHTS_INSET = "86px";
const isMacOS =
  navigator.userAgent.includes("Macintosh") || navigator.platform.startsWith("Mac");

if (isMacOS) {
  document.documentElement.dataset.platform = "macos";
  document.documentElement.style.setProperty(
    "--traffic-lights-inset",
    MACOS_TRAFFIC_LIGHTS_INSET,
  );
}

installDesktopBridge();
installWindowVisibility();
applyGeneralDisplayPreferences();
applyChatTransparency();

const isDetachedChatWindow = window.location.hash.startsWith("#chat-window?");
const isQuickChatWindow = window.location.hash === "#quick-chat";
if (!isDetachedChatWindow && !isQuickChatWindow) offerTour();
if (!isQuickChatWindow) watchWaitingChats();
const ownControls = isWindows() && !isQuickChatWindow;
if (ownControls) {
  document.documentElement.dataset.platform = "windows";
  document.documentElement.style.setProperty("--window-controls-inset", "138px");
  if (isDetachedChatWindow) document.documentElement.style.setProperty("--window-controls-height", "36px");
}
if (isQuickChatWindow) {
  // Kept alive between uses: it follows a language chosen in the main window.
  window.addEventListener("storage", (event) => { if (event.key === LANGUAGE_KEY) window.location.reload(); });
  document.documentElement.style.backgroundColor = "transparent";
  document.body.style.backgroundColor = "transparent";
}

ReactDOM.createRoot(document.getElementById("root") as HTMLElement).render(
  <React.StrictMode>
    <AppErrorBoundary>
      {isDetachedChatWindow ? <DetachedChatWindow /> : isQuickChatWindow ? <QuickChatAuthBoundary><QuickChatWindow /></QuickChatAuthBoundary> : <AuthBoundary><GatewayCompatGate><ConfirmProvider><App /></ConfirmProvider><StorageAccessNotice /></GatewayCompatGate></AuthBoundary>}
    </AppErrorBoundary>
    {ownControls && <WindowControls />}
  </React.StrictMode>,
);
