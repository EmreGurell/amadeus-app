import { t } from "@amadeus/chat-core/i18n";
interface GroupPostWarningResult {
  unknown_mentions?: string[];
  dispatch_failed?: string[];
  no_mentions?: boolean;
}

const NO_MENTIONS_WARNING = t("Hiçbir bot yanıtlamak için seçilmedi. Bir botu @ ile etiketle.");

export function groupPostWarning(result: GroupPostWarningResult): string | null {
  const problems = [
    ...(result.unknown_mentions ?? []).map((agentID) => t("{agentID} bulunamadı", { agentID })),
    ...(result.dispatch_failed ?? []).map((agentID) => t("{agentID} için tur başlatılamadı", { agentID })),
  ];
  if (result.no_mentions) problems.push(NO_MENTIONS_WARNING);
  return problems.length ? problems.join(" · ") : null;
}

export interface GroupNotice {
  groupId: string;
  message: string;
}

interface GroupNoticeRoute {
  page: string;
  groupId?: string;
}

export function groupNoticeForRoute(notice: GroupNotice | null, route: GroupNoticeRoute): GroupNotice | null {
  return route.page === "group-chat" && notice?.groupId === route.groupId ? notice : null;
}
