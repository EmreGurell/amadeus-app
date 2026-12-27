import { chatWorkspaceKey, type ChatRoute } from "@/lib/chat-workspace";

export interface WorkspaceGroup {
  id: string;
  tabs: ChatRoute[];
  selectedKey: string | null;
}
export interface PendingDetach { transferId: string; }
export interface ExternalWorkspaceTab {
  route: ChatRoute;
  windowId: string;
  transferId: string;
}
export interface WorkspaceLayout {
  groups: WorkspaceGroup[];
  activeGroupId: string;
  pendingDetach: Record<string, PendingDetach>;
  externalTabs: Record<string, ExternalWorkspaceTab>;
}
export type WorkspaceLayoutAction =
  | { type: "open"; route: ChatRoute; groupId?: string }
  | { type: "activate"; groupId: string; key?: string }
  | { type: "reorder"; groupId: string; key: string; index: number }
  | { type: "move"; key: string; groupId: string; index: number }
  | { type: "split"; key: string; newGroupId: string }
  | { type: "close"; key: string }
  | { type: "promoteDraft"; draftId: number; sessionId: number }
  | { type: "prepareDetach"; key: string; transferId: string }
  | { type: "commitDetach"; key: string; transferId: string; windowId: string }
  | { type: "rollbackDetach"; key: string; transferId: string }
  | { type: "reattach"; key: string; windowId: string; groupId?: string; index?: number }
  | { type: "externalClosed"; key: string; windowId: string };

export function createWorkspaceLayout(route?: ChatRoute): WorkspaceLayout {
  return { groups: [{ id: "primary", tabs: route ? [route] : [], selectedKey: route ? chatWorkspaceKey(route) : null }],
    activeGroupId: "primary", pendingDetach: {}, externalTabs: {} };
}
export const selectedWorkspaceRoute = (state: WorkspaceLayout, groupId = state.activeGroupId) => {
  const group = state.groups.find((item) => item.id === groupId);
  return group?.tabs.find((route) => chatWorkspaceKey(route) === group.selectedKey) ?? null;
};
function ownerOf(state: WorkspaceLayout, key: string) {
  return state.groups.find((group) => group.tabs.some((route) => chatWorkspaceKey(route) === key));
}
function without<T>(record: Record<string, T>, key: string): Record<string, T> {
  const next = { ...record }; delete next[key]; return next;
}
function indexAt(index: number, length: number): number {
  return Number.isFinite(index) ? Math.min(Math.max(Math.trunc(index), 0), length) : length;
}
function removeTab(group: WorkspaceGroup, key: string): WorkspaceGroup {
  const index = group.tabs.findIndex((route) => chatWorkspaceKey(route) === key);
  if (index < 0) return group;
  const tabs = group.tabs.filter((route) => chatWorkspaceKey(route) !== key);
  return { ...group, tabs, selectedKey: group.selectedKey === key
    ? tabs.length ? chatWorkspaceKey(tabs[Math.min(index, tabs.length - 1)]) : null
    : group.selectedKey };
}
function compact(state: WorkspaceLayout): WorkspaceLayout {
  const populated = state.groups.filter((group) => group.tabs.length);
  const groups = populated.length ? populated : state.groups.slice(0, 1);
  return { ...state, groups, activeGroupId: groups.some((group) => group.id === state.activeGroupId)
    ? state.activeGroupId : groups[0].id };
}
function relocate(state: WorkspaceLayout, key: string, groupId: string, index: number): WorkspaceLayout {
  const source = ownerOf(state, key);
  const target = state.groups.find((group) => group.id === groupId);
  if (!source || !target || state.pendingDetach[key]) return state;
  const route = source.tabs.find((tab) => chatWorkspaceKey(tab) === key)!;
  const groups = state.groups.map((group) => {
    const cleaned = group.id === source.id ? removeTab(group, key) : group;
    if (cleaned.id !== target.id) return cleaned;
    const tabs = [...cleaned.tabs]; tabs.splice(indexAt(index, tabs.length), 0, route);
    return { ...cleaned, tabs, selectedKey: key };
  });
  return compact({ ...state, groups, activeGroupId: target.id });
}

// Pure layout only: never stops a turn, releases an attachment, or discards a
// draft. Adapters decide those side effects for a deliberate close, never for
// reorder/move/split. A conversation key has one owner across local groups and
// external windows; transfer preparation leaves its source tab intact.
export function workspaceLayoutReducer(state: WorkspaceLayout, action: WorkspaceLayoutAction): WorkspaceLayout {
  switch (action.type) {
    case "open": {
      const key = chatWorkspaceKey(action.route);
      if (state.externalTabs[key]) return state;
      const existing = ownerOf(state, key);
      const groupId = existing?.id ?? action.groupId ?? state.activeGroupId;
      if (!state.groups.some((group) => group.id === groupId)) return state;
      return { ...state, activeGroupId: groupId, groups: state.groups.map((group) => group.id !== groupId ? group
        : { ...group, selectedKey: key, tabs: existing ? group.tabs : [...group.tabs, action.route] }) };
    }
    case "activate": {
      const group = state.groups.find((item) => item.id === action.groupId);
      if (!group || action.key && !group.tabs.some((route) => chatWorkspaceKey(route) === action.key)) return state;
      return { ...state, activeGroupId: group.id, groups: state.groups.map((item) => item.id === group.id && action.key
        ? { ...item, selectedKey: action.key } : item) };
    }
    case "reorder": {
      const group = state.groups.find((item) => item.id === action.groupId);
      if (!group || state.pendingDetach[action.key]) return state;
      const index = group.tabs.findIndex((route) => chatWorkspaceKey(route) === action.key);
      if (index < 0) return state;
      const tabs = [...group.tabs]; const [route] = tabs.splice(index, 1);
      tabs.splice(indexAt(action.index, tabs.length), 0, route);
      return { ...state, groups: state.groups.map((item) => item.id === group.id ? { ...item, tabs } : item) };
    }
    case "move": return relocate(state, action.key, action.groupId, action.index);
    case "split": {
      const source = ownerOf(state, action.key);
      if (!source || source.tabs.length < 2 || state.groups.length >= 2 || state.pendingDetach[action.key]
        || !action.newGroupId || state.groups.some((group) => group.id === action.newGroupId)) return state;
      return relocate({ ...state, groups: [...state.groups, { id: action.newGroupId, tabs: [], selectedKey: null }] },
        action.key, action.newGroupId, 0);
    }
    case "close": {
      if (!ownerOf(state, action.key)) return state;
      return compact({ ...state, groups: state.groups.map((group) => removeTab(group, action.key)),
        pendingDetach: without(state.pendingDetach, action.key) });
    }
    case "promoteDraft": {
      if (!Number.isSafeInteger(action.sessionId) || action.sessionId <= 0) return state;
      const from = `draft:${action.draftId}`, to = `session:${action.sessionId}`;
      const source = ownerOf(state, from);
      const external = state.externalTabs[from];
      if (!source && !external) return state;
      // A session already owned by a native window cannot gain a second owner.
      if (state.externalTabs[to] && source) return workspaceLayoutReducer(state, { type: "close", key: from });
      const route: ChatRoute = { page: "chat", sessionId: action.sessionId };
      const existing = ownerOf(state, to);
      if (external) {
        if (existing || state.externalTabs[to]) return { ...state, externalTabs: without(state.externalTabs, from),
          pendingDetach: without(state.pendingDetach, from) };
        return { ...state, externalTabs: { ...without(state.externalTabs, from), [to]: { ...external, route } },
          pendingDetach: without(state.pendingDetach, from) };
      }
      const groups = state.groups.map((group) => {
        const cleaned = removeTab(group, to);
        if (group.id !== source!.id) return cleaned;
        return { ...cleaned, tabs: cleaned.tabs.map((tab) => chatWorkspaceKey(tab) === from ? route : tab),
          selectedKey: cleaned.selectedKey === from ? to : cleaned.selectedKey };
      });
      // Draft promotion invalidates any prepared transfer; a stale ACK cannot
      // detach the newly created session under the old draft identity.
      return compact({ ...state, groups, pendingDetach: without(state.pendingDetach, from) });
    }
    case "prepareDetach": {
      if (!action.transferId || !ownerOf(state, action.key) || state.pendingDetach[action.key]) return state;
      return { ...state, pendingDetach: { ...state.pendingDetach, [action.key]: { transferId: action.transferId } } };
    }
    case "commitDetach": {
      const owner = ownerOf(state, action.key);
      if (!owner || !action.windowId || state.pendingDetach[action.key]?.transferId !== action.transferId) return state;
      const route = owner.tabs.find((tab) => chatWorkspaceKey(tab) === action.key)!;
      return compact({ ...state, groups: state.groups.map((group) => removeTab(group, action.key)),
        pendingDetach: without(state.pendingDetach, action.key),
        externalTabs: { ...state.externalTabs, [action.key]: { route, windowId: action.windowId, transferId: action.transferId } } });
    }
    case "rollbackDetach": {
      if (state.pendingDetach[action.key]?.transferId !== action.transferId) return state;
      return { ...state, pendingDetach: without(state.pendingDetach, action.key) };
    }
    case "reattach": {
      const external = state.externalTabs[action.key];
      const groupId = action.groupId ?? state.activeGroupId;
      if (!external || external.windowId !== action.windowId || !state.groups.some((group) => group.id === groupId)) return state;
      const next = { ...state, externalTabs: without(state.externalTabs, action.key) };
      const opened = workspaceLayoutReducer(next, { type: "open", groupId, route: external.route });
      return action.index === undefined ? opened : workspaceLayoutReducer(opened,
        { type: "reorder", groupId, key: action.key, index: action.index });
    }
    case "externalClosed": {
      if (state.externalTabs[action.key]?.windowId !== action.windowId) return state;
      return { ...state, externalTabs: without(state.externalTabs, action.key) };
    }
  }
}
