import { apiJson, type ChatSession } from "@/lib/api";
import { apiTargetOf, shellSession } from "@/lib/session-ref";

// A new chat's first request names its conversation, and only a saved chat has an
// id the backend knows. So the session is reserved just before that request:
// hidden from every list until the turn ends and gives it its provider id. This
// is an optimisation of the journal, never a gate on sending: a refused, failed
// or slow reservation just means the turn goes out the old way, with no identity.
export const RESERVE_TIMEOUT_MS = 1500;

// Drafts whose reservation is still being asked for: a second send for the same
// draft must not ask again.
const reserving = new Set<string>();
export const isReserving = (key: string) => reserving.has(key);

export async function reserveChatSession(key: string, env: string, body: Record<string, unknown>): Promise<ChatSession | null> {
  reserving.add(key);
  let timer: ReturnType<typeof setTimeout> | undefined;
  let abandoned = false;
  try {
    const request = apiJson<ChatSession>("backend", "POST", "/chat/sessions/reserve", body,
      RESERVE_TIMEOUT_MS, undefined, apiTargetOf(env))
      .then((row) => {
        const shell = shellSession(env, row);
        // Too late to be used: nobody will ever settle it.
        if (abandoned) { void discardChatReservation(shell); return null; }
        return shell;
      });
    return await Promise.race([
      request,
      new Promise<null>((resolve) => { timer = setTimeout(() => { abandoned = true; resolve(null); }, RESERVE_TIMEOUT_MS); }),
    ]);
  } catch (error) {
    console.warn("Sohbet oturumu önceden ayrılamadı; tur kimliksiz gidiyor:", error);
    return null;
  } finally {
    clearTimeout(timer);
    reserving.delete(key);
  }
}

// Best effort: a reservation nobody removes is invisible and the backend drops it after a day.
export async function discardChatReservation(row: ChatSession): Promise<void> {
  try { await apiJson<unknown>("backend", "DELETE", `/chat/sessions/${row.id}`); }
  catch (error) { console.warn("Ayrılmış oturum silinemedi:", error); }
}
