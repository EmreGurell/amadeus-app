import { invoke } from "@tauri-apps/api/core";
import { apiJson, type DashboardSkill } from "@/lib/api";

type Outcome = { status: "code"; code: string } | { status: "denied" | "expired" | "cancelled" };
export type SignInResult = { status: "saved"; skill: DashboardSkill } | { status: "denied" | "expired" | "cancelled" };

/**
 * Signs in to a service in the browser and saves the connection. The app listens for the answer on this computer, the
 * backend trades it for the tokens and keeps them; none of them passes through here.
 * `onSaving`: the person is back, and cancelling no longer undoes anything.
 */
export function signInToConnection(url: string, save: { name: string; description: string; botless?: boolean } | { skill_id: string }, onSaving: () => void): { result: Promise<SignInResult>; cancel: () => void } {
  let cancelled = false;
  let listening: string | undefined;
  const stop = () => { if (listening) void invoke("connection_sign_in_cancel", { id: listening }).catch(() => undefined); };
  const run = async (): Promise<SignInResult> => {
    const { id, redirect_uri } = await invoke<{ id: string; redirect_uri: string }>("connection_sign_in_listen");
    listening = id;
    try {
      if (cancelled) return { status: "cancelled" };
      const flow = await apiJson<{ flow_id: string; state: string; authorization_url: string }>("backend", "POST", "/skills/sign-in/start", { url, redirect_uri });
      if (cancelled) return { status: "cancelled" };
      const outcome = await invoke<Outcome>("connection_sign_in_wait", { id, url: flow.authorization_url, state: flow.state });
      if (cancelled) return { status: "cancelled" };
      if (outcome.status !== "code") return outcome;
      // The backend is saving from here on; there is no way back.
      onSaving();
      return { status: "saved", skill: await apiJson<DashboardSkill>("backend", "POST", "/skills/sign-in/finish", { flow_id: flow.flow_id, code: outcome.code, ...save }) };
    } finally {
      stop();
    }
  };
  return { result: run(), cancel: () => { cancelled = true; stop(); } };
}
