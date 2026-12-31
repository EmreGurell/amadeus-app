import { useEffect, useState } from "react";
import { useNotificationPreferences } from "@/hooks/use-notification-preferences";
import { notifySubagentApproval, setSubagentApprovalBadge } from "@/lib/desktop-bridge";
import { approvalNotificationsDue, type PendingSubagentApproval } from "@/lib/subagent-approval-status";
import { windowFocused } from "@/lib/window-focus";

export const APPROVAL_NOTIFICATION_STORAGE_KEY = "amadeus.subagent-approval-notifications";
const MAX_NOTIFICATION_ATTEMPTS = 3;

// Persist only opaque ids, so reloads and application restarts cannot repeat
// a notification for a permission the user already saw.
const notifiedApprovals = readNotifiedApprovals();
const inFlightApprovals = new Set<string>();
const notificationAttempts = new Map<string, { count: number; poll: number }>();

function readNotifiedApprovals(): Set<string> {
  if (typeof window === "undefined") return new Set();
  try {
    const ids: unknown = JSON.parse(window.localStorage.getItem(APPROVAL_NOTIFICATION_STORAGE_KEY) ?? "[]");
    return new Set(Array.isArray(ids) ? ids.filter((id): id is string => typeof id === "string") : []);
  } catch {
    console.warn("İzin bildirimi geçmişi okunamadı.");
    return new Set();
  }
}

function rememberNotification(id: string): void {
  notifiedApprovals.add(id);
  try {
    window.localStorage.setItem(APPROVAL_NOTIFICATION_STORAGE_KEY, JSON.stringify([...notifiedApprovals]));
  } catch {
    console.warn("İzin bildirimi geçmişi kaydedilemedi.");
  }
}

async function sendNotification(approval: { id: string; agentName: string; toolName: string }, chat?: number): Promise<void> {
  try {
    await notifySubagentApproval(approval.agentName, approval.toolName, chat);
    rememberNotification(approval.id);
  } catch {
    console.warn("Yardımcı bot izin bildirimi gösterilemedi.");
  } finally {
    inFlightApprovals.delete(approval.id);
  }
}

function notifyDueApprovals(pending: PendingSubagentApproval[], focused: boolean, now: number, chat?: number): void {
  for (const approval of approvalNotificationsDue(pending, notifiedApprovals, focused, now)) {
    const attempts = notificationAttempts.get(approval.id);
    // Re-renders in the same poll must not consume the retry budget.
    if (inFlightApprovals.has(approval.id) || (attempts?.count ?? 0) >= MAX_NOTIFICATION_ATTEMPTS || attempts?.poll === now) continue;
    notificationAttempts.set(approval.id, { count: (attempts?.count ?? 0) + 1, poll: now });
    inFlightApprovals.add(approval.id);
    void sendNotification(approval, chat);
  }
}

export function useSubagentApprovalAlerts(pending: PendingSubagentApproval[], now: number, chat?: number): void {
  const { subagentApproval: notify, dockBadge: badge } = useNotificationPreferences();
  const [focused, setFocused] = useState(windowFocused);
  useEffect(() => {
    const update = () => setFocused(windowFocused());
    window.addEventListener("focus", update);
    window.addEventListener("blur", update);
    document.addEventListener("visibilitychange", update);
    return () => {
      window.removeEventListener("focus", update);
      window.removeEventListener("blur", update);
      document.removeEventListener("visibilitychange", update);
    };
  }, []);

  useEffect(() => { if (notify) notifyDueApprovals(pending, focused, now, chat); }, [pending, focused, now, notify, chat]);

  useEffect(() => {
    void setSubagentApprovalBadge(badge ? pending.length : 0)
      .catch(() => console.warn("Bekleyen izin rozeti güncellenemedi."));
  }, [pending.length, badge]);
  useEffect(() => () => {
    void setSubagentApprovalBadge(0)
      .catch(() => console.warn("Bekleyen izin rozeti temizlenemedi."));
  }, []);
}
