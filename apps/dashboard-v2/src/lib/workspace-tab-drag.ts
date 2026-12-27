export const WORKSPACE_TAB_DRAG_TYPE = "application/x-amadeus-chat-tab";
export interface WorkspaceTabDrag { key: string; groupId: string; }
export function readWorkspaceTabDrag(transfer: Pick<DataTransfer, "getData">): WorkspaceTabDrag | null {
  try {
    const value = JSON.parse(transfer.getData(WORKSPACE_TAB_DRAG_TYPE));
    return value && typeof value.key === "string" && /^(draft|session):/.test(value.key)
      && typeof value.groupId === "string" ? { key: value.key, groupId: value.groupId } : null;
  } catch { return null; }
}
export const isWorkspaceTabDrag = (transfer: Pick<DataTransfer, "types">) => Array.from(transfer.types).includes(WORKSPACE_TAB_DRAG_TYPE);
