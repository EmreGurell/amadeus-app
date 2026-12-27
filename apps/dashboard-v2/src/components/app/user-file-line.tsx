import { ChatFiles } from "@/components/app/file-views";
import { DeliverySource, filesOf, noticeTime } from "@/components/app/user-notice-line";
import type { TranscriptItem } from "@/lib/transcript";
import { oneLine } from "@amadeus/chat-core/plain-text";
import { t } from "@amadeus/chat-core/i18n";

export const SMALL_BUTTON = "shrink-0 rounded-md border border-white/12 px-2 py-0.5 text-[12px] text-foreground hover:bg-white/10 focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-40";

// Files the model handed to the person (H7.3c, SendFileToUser), each drawn as what it is (file-views.tsx). Their names
// and the caption are the model's: plain text on one line, without invisible characters. Indented like a notice
// (user-notice-line.tsx).
export function UserFileLine({ item }: { item: TranscriptItem }) {
  const time = noticeTime(item.at);
  const caption = oneLine(item.caption);
  return <div data-user-file="" className="ml-9 flex min-w-0 max-w-[560px] flex-col gap-2 text-[13px] leading-5 text-foreground">
    {(caption || item.sourceName) && <p className="wrap-anywhere"><DeliverySource item={item} />{caption || t("Dosya gönderildi")}</p>}
    <ChatFiles files={filesOf(item)} />
    {time && <time dateTime={item.at} title={time.full} className="text-[12px] leading-4 text-muted-foreground tabular-nums">{time.clock}</time>}
  </div>;
}
