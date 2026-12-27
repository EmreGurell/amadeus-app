import { FindingsList } from "@/components/app/findings-list";
import { UserArtifactLine } from "@/components/app/user-artifact-line";
import { UserFileLine } from "@/components/app/user-file-line";
import { UserNoticeLine } from "@/components/app/user-notice-line";
import type { TranscriptItem } from "@/lib/transcript";

// A turn's notices, files and pages to the person (splitUserNotices), as the main chat and a sub-agent's view draw them.
// `artifacts` holds the newest version of each page (newestArtifacts).
export function UserDeliveryLines({ notices, artifacts }: { notices: TranscriptItem[]; artifacts: Map<string, number> }) {
  return notices.map((notice) => notice.kind === "user_file" ? <UserFileLine key={notice.id} item={notice} />
    : notice.kind === "user_artifact"
      ? <UserArtifactLine key={notice.id} item={notice} newest={notice.artifactId ? artifacts.get(notice.artifactId) : undefined} />
      : notice.kind === "tool" ? <FindingsList key={notice.id} item={notice} />
      : <UserNoticeLine key={notice.id} item={notice} />);
}
