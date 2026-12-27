import { useMemo, useRef } from "react";
import type { ChatSession } from "@/lib/api";
import { canOfferAccountMove, fetchMoveTargets, patchSessionAccount, postAccountMove } from "@/lib/chat-account-move";
import { useGatewayMeta } from "@/lib/gateway-compat";

/** What the usage limit card gets to move a limited chat to another account (H8.5b). */
export interface ChatAccountMove {
  /** The accounts the chat may move to, asked of the gateway. */
  loadTargets: () => Promise<string[]>;
  /** Moves the chat (its file, the gateway's record, the app's row) and returns once the app's state shows the account. */
  move: (accountId: string) => Promise<void>;
}

const REFRESH_WAIT_MS = 2_000;
const sleep = (ms: number) => new Promise<void>((resolve) => { window.setTimeout(resolve, ms); });

// Offered only for this Mac's saved Claude chat with a provider session, on a gateway that has the route.
export function useChatAccountMove({ remote, row, onSessionsChanged }: {
  remote: boolean;
  row: ChatSession | null;
  onSessionsChanged: () => void | Promise<void>;
}): ChatAccountMove | undefined {
  const meta = useGatewayMeta();
  const offered = canOfferAccountMove({ remote, row, meta });
  const rowAccountRef = useRef(row?.account_id ?? null);
  rowAccountRef.current = row?.account_id ?? null;
  const onChangedRef = useRef(onSessionsChanged);
  onChangedRef.current = onSessionsChanged;
  const rowId = row?.id ?? null;
  const cli = row?.cli_session_id ?? null;
  const account = row?.account_id ?? null;
  const agentChat = Boolean(row?.agent_id);
  return useMemo(() => {
    if (!offered || rowId === null || !cli) return undefined;
    return {
      loadTargets: () => fetchMoveTargets(cli, account),
      move: async (accountId: string) => {
        await postAccountMove(cli, accountId, account);
        // The move stands from here. The app's row follows it (an agent's chat takes its account from the agent, so
        // it keeps none); if that fails the gateway's own record still decides which account the next turn runs on.
        let rowFollows = false;
        if (!agentChat) {
          try { await patchSessionAccount(rowId, accountId); rowFollows = true; }
          catch (error) { console.warn("Sohbet satırının hesabı güncellenemedi; devam ediliyor:", error instanceof Error ? error.name : "hata"); }
        }
        try { await onChangedRef.current(); } catch { /* the list reloads by itself later */ }
        // The next turn reads the row from the app's state: wait (briefly) until that state names the new account.
        for (let waited = 0; rowFollows && rowAccountRef.current !== accountId && waited < REFRESH_WAIT_MS; waited += 25) await sleep(25);
      },
    };
  }, [offered, rowId, cli, account, agentChat]);
}
