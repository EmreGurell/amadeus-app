import { createContext, createElement, useContext, useEffect, useState, type ReactNode } from "react";

// Plan mode is chosen per chat. A saved chat keeps it in localStorage (per
// device); every choice is also held in memory by scope, so a draft keeps its
// own while another chat is open, and a draft's choice moves to the chat its
// first message creates.
const storageKey = (scope: string) => `amadeus.plan-mode.${scope}`;
const chosen = new Map<string, boolean>();
const listeners = new Set<() => void>();
const PlanModeScope = createContext<string | null>(null);
export function ChatPlanModeScopeProvider({ scope, children }: { scope: string; children?: ReactNode }) {
  return createElement(PlanModeScope.Provider, { value: scope }, children);
}
export function useChatPlanModeScope(): string | null { return useContext(PlanModeScope); }

export function readPlanMode(scope: string): boolean {
  const remembered = chosen.get(scope);
  if (remembered !== undefined) return remembered;
  if (!scope.startsWith("session:")) return false;
  try { return localStorage.getItem(storageKey(scope)) === "1"; } catch { return false; }
}

// Every write to a chat's plan state (a choice, the turn's plan_mode event, the plan's approval, a gateway answer)
// counts here: a gateway read that left before one of them is older than the state and is dropped.
const versions = new Map<string, number>();
export function planModeVersion(scope: string): number { return versions.get(scope) ?? 0; }

export function writePlanMode(scope: string, on: boolean) {
  versions.set(scope, planModeVersion(scope) + 1);
  chosen.set(scope, on);
  listeners.forEach((listener) => listener());
  if (!scope.startsWith("session:")) return;
  try {
    if (on) localStorage.setItem(storageKey(scope), "1");
    else localStorage.removeItem(storageKey(scope));
  } catch { /* the choice then lasts until the page reloads */ }
}

// An explicit scope is required to change a chat. A card outside a scoped
// provider must not affect whichever pane happened to mount last.
export function closeActivePlanMode(scope: string | null = null) {
  if (scope !== null) writePlanMode(scope, false);
}

export function useChatPlanMode(scope: string) {
  const [, setVersion] = useState(0);
  useEffect(() => {
    const listener = () => setVersion((version) => version + 1);
    listeners.add(listener);
    return () => { listeners.delete(listener); };
  }, [scope]);
  const change = (next: boolean) => writePlanMode(scope, next);
  return { on: readPlanMode(scope), change };
}

// The gateway owns a chat's plan state (H5.1f); this store is the draft's choice and an offline copy, overwritten by
// what the gateway says. A draft has no gateway session: a Plan chosen there waits here until its first turn made it
// a chat, and useChatPermissionPreset then writes it.
const awaitingGateway = new Set<string>();
export function markPlanAwaitingGateway(scope: string, waiting: boolean) {
  if (waiting) awaitingGateway.add(scope);
  else awaitingGateway.delete(scope);
}
export function takePlanAwaitingGateway(scope: string): boolean { return awaitingGateway.delete(scope); }

// The first message made a draft a chat: the draft's plan choice (as it stands now) moves to it. When the first turn
// went to a target without plan mode (planAvailable false), the choice is dropped: the chat starts out of Plan and
// nothing waits to be written to its gateway.
export function carryDraftPlanMode(draftScope: string, sessionScope: string, planAvailable = true) {
  const waiting = awaitingGateway.delete(draftScope);
  if (!readPlanMode(draftScope)) return;
  if (!planAvailable) {
    writePlanMode(draftScope, false);
    writePlanMode(sessionScope, false);
    return;
  }
  writePlanMode(sessionScope, true);
  if (waiting) awaitingGateway.add(sessionScope);
}

/** For tests: forget the in-memory choices. */
export function resetPlanModeMemory() { chosen.clear(); awaitingGateway.clear(); versions.clear(); }
