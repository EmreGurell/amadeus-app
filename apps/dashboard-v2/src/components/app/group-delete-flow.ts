import { t, tServer } from "@amadeus/chat-core/i18n";
interface GroupDeleteFlowOptions {
  isOpen: boolean;
  closeRoom: () => Promise<unknown>;
  deleteRoom: () => Promise<unknown>;
  refreshRooms: () => Promise<unknown>;
}

export async function runGroupDeleteFlow({ isOpen, closeRoom, deleteRoom, refreshRooms }: GroupDeleteFlowOptions): Promise<void> {
  if (isOpen) await closeRoom();

  try {
    await deleteRoom();
  } catch (error) {
    await refreshRooms();
    const message = groupDeleteErrorMessage(error);
    if (error instanceof Error && error.message === message) throw error;
    throw new Error(message);
  }

  await refreshRooms();
}

export function groupDeleteErrorMessage(error: unknown): string {
  const record = typeof error === "object" && error !== null
    ? error as { raw?: unknown; body?: unknown; message?: unknown }
    : null;
  const body = typeof record?.raw === "string" ? record.raw : typeof record?.body === "string"
    ? record.body
    : typeof record?.message === "string" ? record.message : String(error);
  try {
    const response = JSON.parse(body) as { error?: unknown; message?: unknown };
    const detail = typeof response.error === "string" ? response.error
      : typeof response.message === "string" ? response.message : body;
    // A server that has not been updated yet still says it the old way.
    const runningAgentPrefix = ["Çalışan bot var:", "Çalışan ajan var:"].find((prefix) => detail.startsWith(prefix));
    if (runningAgentPrefix) {
      const agentName = detail.slice(runningAgentPrefix.length).trim();
      if (agentName) return t("{agentName} hâlâ çalışıyor; bitmesini bekle", { agentName });
    }
    return tServer(detail);
  } catch {
    return tServer(body.trim()) || t("Grup sohbeti silinemedi");
  }
}
