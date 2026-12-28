import { useCallback, useEffect, useRef, useState } from "react";
import { invoke } from "@tauri-apps/api/core";
import { openUrl } from "@tauri-apps/plugin-opener";
import { t } from "@amadeus/chat-core/i18n";

// Sign-in providers. Tokens never reach the webview: Rust talks to the backend,
// stores the Amadeus session in the Keychain and returns account metadata only.
export type AuthProvider = "google" | "github";
export type ProviderIntent = "login" | "setup" | "link";
export interface ProviderUser { id: string; username: string }
export interface ProviderSession { user: ProviderUser; expires_at: string }
export interface ProviderFlow { flow_id: string; user_code: string; verification_uri: string; expires_in: number; interval: number }
export type ProviderPoll =
  | { status: "pending" | "expired" | "denied" | "error" | "not_linked" | "linked" | "linked_elsewhere" }
  | { status: "verified"; suggested_username: string }
  | ({ status: "signed_in" } & ProviderSession);
export interface AccountView {
  id: string; username: string; has_password: boolean;
  providers: { provider: AuthProvider; handle: string | null }[];
}

export type SignInOptions = Record<AuthProvider, boolean>;
export interface GoogleStatus { client: boolean; backend: boolean }

export const authProviderClient = {
  start: (provider: AuthProvider, intent: ProviderIntent) =>
    invoke<ProviderFlow>("auth_provider_start", { provider, intent }),
  poll: (provider: AuthProvider, flowId: string, link: boolean) =>
    invoke<ProviderPoll>("auth_provider_poll", { provider, flowId, link }),
  cancel: (provider: AuthProvider, flowId: string) => invoke<void>("auth_provider_cancel", { provider, flowId }),
  setup: async (provider: AuthProvider, flowId: string, username: string): Promise<ProviderSession> => {
    if (provider === "github") return invoke<ProviderSession>("auth_provider_setup", { provider, flowId, username });
    const reply = await invoke<ProviderPoll>("auth_google_setup", { flowId, username });
    if (reply.status !== "signed_in") throw new Error(t("Google hesabı oluşturulamadı"));
    return { user: reply.user, expires_at: reply.expires_at };
  },
  // Google runs in Rust end to end: browser, loopback redirect, code exchange.
  googleSignIn: (flowId: string, intent: ProviderIntent) => invoke<ProviderPoll>("auth_google_sign_in", { flowId, intent }),
  googleStatus: () => invoke<GoogleStatus>("auth_google_status"),
  // Only what the server can finish; anything else is not offered.
  options: () => invoke<SignInOptions>("auth_sign_in_options"),
  // Copies this Mac's existing Google desktop client into the Keychain.
  googleImport: () => invoke<GoogleStatus>("auth_google_import_config"),
  account: () => invoke<AccountView>("auth_account"),
  rename: (username: string) => invoke<AccountView>("auth_rename", { username }),
  unlink: (provider: AuthProvider) => invoke<AccountView>("auth_provider_unlink", { provider }),
  setPassword: (password: string, currentPassword: string | null) =>
    invoke<void>("auth_set_password", { password, currentPassword }),
  openVerification: (url: string) => openUrl(url),
};

export function useSignInOptions(enabled: boolean): SignInOptions {
  const [options, setOptions] = useState<SignInOptions>({ google: false, github: false });
  useEffect(() => {
    if (!enabled) return;
    let live = true;
    authProviderClient.options().then((value) => { if (live && value) setOptions({ google: value.google === true, github: value.github === true }); }, () => {});
    return () => { live = false; };
  }, [enabled]);
  return options;
}

export type DeviceFlowState =
  | { phase: "idle" }
  | { phase: "starting" }
  | { phase: "waiting"; flow: ProviderFlow }
  | { phase: "browser"; flowId: string }
  | { phase: "verified"; flowId: string; suggestedUsername: string }
  | { phase: "done"; result: ProviderPoll }
  | { phase: "failed"; reason: "expired" | "denied" | "error" | "not_linked" | "linked_elsewhere" | "start" };

const terminalFailures = new Set(["expired", "denied", "error", "not_linked", "linked_elsewhere"]);

function randomFlowId(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  return Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
}

// Runs one provider sign-in. GitHub: device flow polled at its interval.
// Google: one Rust call that waits for the browser. Unmount or cancel stops
// it in Rust too; late replies are dropped unless Rust already signed in.
export function useDeviceFlow(provider: AuthProvider, intent: ProviderIntent, onDone: (result: ProviderPoll) => void) {
  const [state, setState] = useState<DeviceFlowState>({ phase: "idle" });
  const run = useRef(0);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  // The flow Rust may still sign in with; abandoning it must tell Rust too,
  // or a poll already in flight could store a session the user cancelled.
  const live = useRef<string | null>(null);
  const done = useRef(onDone);
  done.current = onDone;

  const stop = useCallback(() => {
    run.current += 1;
    if (timer.current) clearTimeout(timer.current);
    timer.current = null;
    if (live.current) void authProviderClient.cancel(provider, live.current).catch(() => {});
    live.current = null;
  }, [provider]);
  useEffect(() => stop, [stop]);

  const cancel = useCallback(() => { stop(); setState({ phase: "idle" }); }, [stop]);

  const start = useCallback(async () => {
    stop();
    const id = run.current;
    const finish = (reply: ProviderPoll, flowId: string) => {
      // A cancel that lost the race to Rust/the backend: report what really
      // happened (signed in, or linked) so the screen does not lie about it.
      if (id !== run.current) { if (reply.status === "signed_in" || reply.status === "linked") done.current(reply); return; }
      if (reply.status === "verified") { setState({ phase: "verified", flowId, suggestedUsername: reply.suggested_username }); return; }
      live.current = null;
      if (terminalFailures.has(reply.status)) { setState({ phase: "failed", reason: reply.status as "error" }); return; }
      setState({ phase: "done", result: reply });
      done.current(reply);
    };
    if (provider === "google") {
      const flowId = randomFlowId();
      live.current = flowId;
      setState({ phase: "browser", flowId });
      let reply: ProviderPoll;
      try { reply = await authProviderClient.googleSignIn(flowId, intent); }
      catch { reply = { status: "error" }; }
      finish(reply, flowId);
      return;
    }
    setState({ phase: "starting" });
    let flow: ProviderFlow;
    try { flow = await authProviderClient.start(provider, intent); }
    catch { if (id === run.current) setState({ phase: "failed", reason: "start" }); return; }
    // Abandoned while starting: release the flow the backend just opened.
    if (id !== run.current) { void authProviderClient.cancel(provider, flow.flow_id).catch(() => {}); return; }
    live.current = flow.flow_id;
    setState({ phase: "waiting", flow });
    const tick = async () => {
      let reply: ProviderPoll;
      try { reply = await authProviderClient.poll(provider, flow.flow_id, intent === "link"); }
      // A failed poll ends this attempt; release the flow so it holds no slot.
      catch { reply = { status: "error" }; void authProviderClient.cancel(provider, flow.flow_id).catch(() => {}); }
      // Rust already stored a session it reports as signed in; a cancel that
      // lost that race must not leave the app looking signed out over it.
      if (id === run.current && reply.status === "pending") { timer.current = setTimeout(() => { void tick(); }, flow.interval * 1000); return; }
      finish(reply, flow.flow_id);
    };
    timer.current = setTimeout(() => { void tick(); }, flow.interval * 1000);
  }, [provider, intent, stop]);

  const confirmUsername = useCallback(async (username: string) => {
    if (state.phase !== "verified") return;
    const id = run.current;
    const reply = await authProviderClient.setup(provider, state.flowId, username);
    if (id !== run.current) { done.current({ status: "signed_in", ...reply }); return; }
    live.current = null;
    const result: ProviderPoll = { status: "signed_in", ...reply };
    setState({ phase: "done", result });
    done.current(result);
  }, [provider, state]);

  return { state, start, cancel, confirmUsername };
}

type FailureReason = Extract<DeviceFlowState, { phase: "failed" }>["reason"];
const providerLabel: Record<AuthProvider, string> = { google: "Google", github: "GitHub" };

export function flowFailureCopy(provider: AuthProvider, reason: FailureReason): string {
  const name = providerLabel[provider];
  switch (reason) {
    case "start": return t("{name} girişi başlatılamadı. Bağlantını kontrol edip yeniden dene.", { name });
    case "expired": return provider === "github" ? t("Kodun süresi doldu. Yeniden deneyebilirsin.") : t("Google girişi zaman aşımına uğradı. Yeniden deneyebilirsin.");
    case "denied": return t("{name}'da izin verilmedi.", { name });
    case "error": return t("{name} girişi tamamlanamadı. Yeniden deneyebilirsin.", { name });
    case "not_linked": return t("Bu {name} hesabı bu bilgisayardaki Amadeus hesabına bağlı değil. Parolanla girip Ayarlar > Hesap bölümünden bağlayabilirsin.", { name });
    case "linked_elsewhere": return t("Bu {name} hesabı başka bir Amadeus hesabına bağlı.", { name });
  }
}
