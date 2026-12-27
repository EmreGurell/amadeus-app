import { openUrl } from "@tauri-apps/plugin-opener";
import { t } from "@amadeus/chat-core/i18n";

const WEB_LINK = /^(https?|mailto):/i;
const NOTICE_MS = 1600;
let notice: { element: HTMLElement; timer: number } | null = null;

export function isWebLink(href: string): boolean {
  return WEB_LINK.test(href);
}

// A short word next to the clicked link. One at a time, outside React: the link may be redrawn while the answer streams.
function showNotice(text: string, anchor?: Element | null): void {
  if (notice) { window.clearTimeout(notice.timer); notice.element.remove(); }
  const element = document.createElement("div");
  element.setAttribute("role", "status");
  element.dataset.linkNotice = "";
  element.className = "pointer-events-none fixed z-[100] rounded-md border border-border bg-popover px-2 py-1 text-[12px] leading-4 text-foreground shadow-md";
  element.textContent = text;
  document.body.appendChild(element);
  const rect = anchor?.getClientRects()[0] ?? anchor?.getBoundingClientRect();
  const size = element.getBoundingClientRect();
  const left = rect ? rect.left : (window.innerWidth - size.width) / 2;
  const above = rect ? rect.top - size.height - 6 : window.innerHeight - size.height - 24;
  element.style.left = `${Math.max(8, Math.min(left, window.innerWidth - size.width - 8))}px`;
  element.style.top = `${above < 8 && rect ? rect.bottom + 6 : above}px`;
  notice = { element, timer: window.setTimeout(() => { element.remove(); notice = null; }, NOTICE_MS) };
}

// A link in a message: one click opens it in the browser and puts its address on the clipboard. An address the browser
// cannot open (a file path the bot wrote as a link) is only copied. The copy goes first: opening takes the focus away.
export async function openAndCopyLink(href: string, anchor?: Element | null): Promise<void> {
  const address = isWebLink(href) ? href : safeDecode(href);
  const copying = Promise.resolve().then(() => navigator.clipboard.writeText(address)).then(() => true, () => false);
  const opening = isWebLink(href) ? openUrl(href).then(() => true, (error: unknown) => {
    console.warn("Bağlantı açılamadı:", error);
    return false;
  }) : Promise.resolve(null);
  const [copied, opened] = await Promise.all([copying, opening]);
  if (opened === false) showNotice(copied ? t("Bağlantı açılamadı, adresi kopyalandı") : t("Bağlantı açılamadı"), anchor);
  else showNotice(copied ? t("Kopyalandı") : t("Kopyalanamadı"), anchor);
}

function safeDecode(href: string): string {
  try { return decodeURIComponent(href); } catch { return href; }
}
