import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from "react";
import { invoke } from "@tauri-apps/api/core";
import { emit, listen, type UnlistenFn } from "@tauri-apps/api/event";
import { AuthConnectionScreen, AuthScreen } from "@/components/app/auth-screen";
import { SessionContent } from "@/components/ui/session-visibility";

import { authProviderClient, type AuthProvider, type ProviderSession } from "@/lib/auth-provider-client";
import { t } from "@amadeus/chat-core/i18n";

interface AuthUser { kind: string; id: string; name: string; linked_providers?: AuthProvider[] }
interface AuthStatus { setup_required: boolean; user: AuthUser | null; local?: boolean }
interface LoginReply { user: { id: string; username: string }; expires_at: string }
type Screen = "checking" | "setup" | "login" | "ready" | "error";
interface AuthState {
  screen: Screen;
  user: AuthUser | null;
  retainedUserId: string | null;
  lockedUser: AuthUser | null;
  message: string | null;
  busy: boolean;
  // This app owns the backend on this Mac (Hermes model): Rust signs in with
  // the local owner key, so there is no login or lock screen.
  local: boolean;
}
interface DesktopAuth {
  user: AuthUser | null; logout: () => Promise<void>; busy: boolean; local: boolean;
  setLinkedProviders: (providers: AuthProvider[]) => void;
  setUsername: (name: string) => void;
}
const AuthContext = createContext<DesktopAuth | null>(null);
export function useDesktopAuth() { return useContext(AuthContext); }

// The services start together with the app; no answer yet is not an error until then.
export const START_LIMIT_MS = 45_000;
const START_RETRY_MS = 500;

export const CREDENTIALS_ERROR = t("Kullanıcı adı ya da parola hatalı.");

function credentialsError(error: unknown, setup: boolean): string {
  // Never render transport errors: they can contain URLs or request data.
  const status = typeof error === "string" ? /^Kimlik doğrulama işlemi başarısız \(HTTP (\d+)\)$/.exec(error)?.[1] : null;
  if (status === "401") return CREDENTIALS_ERROR;
  if (status === "429") return t("Çok fazla giriş denemesi yapıldı. Bir süre bekleyip yeniden dene.");
  if (setup && status === "403") return t("İlk hesabı sunucunun bulunduğu makinede doğrudan oluşturmalısın. Uzaktan veya proxy üzerinden kurulum yapılamaz.");
  if (setup && status === "409") return t("Hesap zaten oluşturulmuş. Oturumu yeniden kontrol ederek giriş ekranına geçebilirsin.");
  if (status === "400") return t("Kullanıcı adı ve parola kurallarını kontrol et.");
  return t("İşlem tamamlanamadı. Bağlantıyı kontrol edip yeniden dene. Oturum kaydedildiyse oturumu yeniden kontrol ederek devam edebilirsin.");
}


export function AuthBoundary({ children }: { children: ReactNode }) {
  const [state, setState] = useState<AuthState>({ screen: "checking", user: null, retainedUserId: null, lockedUser: null, message: null, busy: false, local: false });
  const [attempt, setAttempt] = useState(0);
  const generation = useRef(0);
  const previousChatWindowUserId = useRef<string | null>(null);
  const live = useRef(false);
  const loggingOut = useRef(false);
  const submitting = useRef<number | null>(null);
  const screen = useRef<Screen>("checking");
  screen.current = state.screen;
  const starting = useRef<{ until: number; timer?: ReturnType<typeof setTimeout> }>({ until: 0 });
  const localRef = useRef(false);
  localRef.current = state.local;

  useEffect(() => {
    // A logout/account switch must not leave another webview holding the previous account's seed.
    const previousUserId = previousChatWindowUserId.current;
    previousChatWindowUserId.current = state.retainedUserId;
    if (previousUserId !== null && previousUserId !== state.retainedUserId && "__TAURI_INTERNALS__" in window) {
      void invoke("chat_window_reset").catch(() => {});
    }
    // Cross-window notification carries no identity or credential. Quick Chat revalidates in Rust.
    void emit("desktop-auth-changed", { authenticated: state.screen === "ready", reset: state.retainedUserId === null }).catch(() => {});
  }, [state.screen, state.retainedUserId]);

  // Logins return no provider list; the expired screen needs it to offer
  // "GitHub ile devam et", so read it once the session is ready.
  const setLinkedProviders = useCallback((providers: AuthProvider[], userId?: string) => {
    setState((current) => current.user && (!userId || current.user.id === userId)
      ? { ...current, user: { ...current.user, linked_providers: providers } } : current);
  }, []);
  const readyUserId = state.screen === "ready" && state.user && !state.user.linked_providers ? state.user.id : null;
  useEffect(() => {
    if (!readyUserId) return;
    authProviderClient.account().then((account) => {
      if (live.current && Array.isArray(account?.providers)) setLinkedProviders(account.providers.map((item) => item.provider), readyUserId);
    }, () => {});
  }, [readyUserId, setLinkedProviders]);

  // Silent renewal for the local backend: no checking screen, no lock screen.
  const renewLocal = useCallback(async () => {
    const request = ++generation.current;
    try {
      const status = await invoke<AuthStatus>("auth_status");
      if (!live.current || request !== generation.current) return;
      if (status.user) {
        const renewed = status.user;
        setState((current) => ({ ...current, screen: "ready", user: renewed, retainedUserId: current.retainedUserId ?? renewed.id, local: status.local === true }));
        // The screen never left "ready", so the effect below will not fire:
        // tell Quick Chat (which locked on the same expiry) that it may resume.
        void emit("desktop-auth-changed", { authenticated: true, reset: false }).catch(() => {});
        return;
      }
    } catch { /* fall through to the error screen */ }
    if (live.current && request === generation.current) setState((current) => ({ ...current, screen: "error", user: null, busy: false,
      message: t("Hesap durumu kontrol edilemedi. Bağlantıyı kontrol edip yeniden dene.") }));
  }, []);

  const check = useCallback(async () => {
    const request = ++generation.current;
    clearTimeout(starting.current.timer); starting.current.timer = undefined;
    setState((current) => ({ ...current, screen: "checking", user: null, message: null, busy: true }));
    try {
      const status = await invoke<AuthStatus>("auth_status");
      if (!live.current || request !== generation.current) return;
      starting.current.until = 0;
      setState((current) => ({ ...current,
        screen: status.setup_required ? "setup" : status.user ? "ready" : "login",
        user: status.setup_required ? null : status.user,
        retainedUserId: status.user?.id ?? current.retainedUserId, lockedUser: status.user ? null : current.lockedUser, message: null, busy: false,
        local: status.local === true,
      }));
    } catch {
      if (!live.current || request !== generation.current) return;
      if (Date.now() < starting.current.until) {
        starting.current.timer = setTimeout(() => { if (live.current && request === generation.current) void check(); }, START_RETRY_MS);
        return;
      }
      setState((current) => ({ ...current,
        screen: "error", user: null, message: t("Hesap durumu kontrol edilemedi. Bağlantıyı kontrol edip yeniden dene."), busy: false,
      }));
    }
  }, []);

  useEffect(() => {
    live.current = true;
    // Only at the start of the app: "try again" is told at once.
    if (attempt === 0) starting.current.until = Date.now() + START_LIMIT_MS;
    let active = true;
    const stops: UnlistenFn[] = [];
    const addListener = async (event: string, handler: () => void) => {
      const stop = await listen(event, () => { if (active) handler(); });
      if (active) stops.push(stop); else stop();
    };
    const start = async () => {
      try {
        await addListener("backend-session-expired", () => {
          // Another window may report its old session while Rust saves this login.
          if (loggingOut.current || submitting.current !== null || screen.current === "setup") return;
          // Local backend: Rust renews with the owner key; keep the workspace on screen.
          if (localRef.current) { void renewLocal(); return; }
          ++generation.current;
          setState((current) => ({ ...current, screen: "login", lockedUser: current.user ?? current.lockedUser, user: null, busy: false,
            message: null,
          }));
        });
        await addListener("backend-ready", () => {
          if (screen.current === "error" || starting.current.timer !== undefined) void check();
        });
        if (active) await check();
      } catch {
        if (active) setState((current) => ({ ...current, screen: "error", busy: false,
          message: t("Oturum olayları dinlenemedi. Uygulamayı yeniden açıp tekrar dene."),
        }));
      }
    };
    void start();
    return () => {
      active = false;
      live.current = false;
      clearTimeout(starting.current.timer);
      ++generation.current;
      stops.forEach((stop) => stop());
    };
  }, [check, attempt]);

  const submit = async (username: string, password: string) => {
    const request = ++generation.current;
    submitting.current = request;
    const setup = state.screen === "setup";
    setState((current) => ({ ...current, busy: true, message: null }));
    try {
      const reply = await invoke<LoginReply>(setup ? "auth_setup" : "auth_login", { username, password });
      if (!live.current || request !== generation.current) return;
      setState({ screen: "ready", user: { kind: "user", id: reply.user.id, name: reply.user.username },
        retainedUserId: reply.user.id, lockedUser: null, message: null, busy: false, local: false });
    } catch (error) {
      if (live.current && request === generation.current) setState((current) => ({ ...current,
        busy: false, message: credentialsError(error, setup),
      }));
    } finally {
      if (submitting.current === request) submitting.current = null;
    }
  };

  // Rust already stored the session; only the account metadata arrives here.
  const providerSession = (reply: ProviderSession) => {
    if (!live.current || loggingOut.current) return;
    ++generation.current;
    setState({ screen: "ready", user: { kind: "user", id: reply.user.id, name: reply.user.username },
      retainedUserId: reply.user.id, lockedUser: null, message: null, busy: false, local: false });
  };

  const logout = async () => {
    if (loggingOut.current) return;
    loggingOut.current = true;
    const request = ++generation.current;
    // Discard the app and drafts on deliberate logout, including failed remote revocation.
    setState({ screen: "checking", user: null, retainedUserId: null, lockedUser: null, message: null, busy: true, local: false });
    let message: string | null = null;
    try { await invoke<void>("auth_logout"); }
    catch { message = t("Çıkış işlemi tamamen doğrulanamadı. Sunucudaki oturum açık kalmış olabilir. Yeniden denemek için uygulamayı açıp hesabından çıkış yap."); }
    loggingOut.current = false;
    if (live.current && request === generation.current) setState({ screen: "login", user: null,
      retainedUserId: null, lockedUser: null, message, busy: false, local: false });
  };

  return <AuthContext.Provider value={{ user: state.user, logout, busy: state.busy, local: state.local, setLinkedProviders,
    setUsername: (name: string) => { setState((current) => current.user ? { ...current, user: { ...current.user, name } } : current); } }}>
    {state.retainedUserId !== null && <SessionContent key={state.retainedUserId} visible={state.screen === "ready"}>
      {children}
    </SessionContent>}
    {state.screen === "checking" && <AuthConnectionScreen />}
    {state.screen === "error" && <AuthConnectionScreen offline onRetry={() => { setAttempt((value) => value + 1); }} />}
    {(state.screen === "setup" || state.screen === "login") && <AuthScreen key={`${state.screen}-${state.lockedUser ? "expired" : "fresh"}`}
      setup={state.screen === "setup"} busy={state.busy} message={state.message} onSubmit={submit} onProviderSession={providerSession} onCheck={() => { void check(); }}
      expiredUsername={state.lockedUser?.name} linkedProviders={state.lockedUser?.linked_providers}
      onSwitchAccount={() => {
        ++generation.current;
        setState({ screen: "login", user: null, retainedUserId: null, lockedUser: null, message: null, busy: false, local: false });
      }} />}

  </AuthContext.Provider>;
}
