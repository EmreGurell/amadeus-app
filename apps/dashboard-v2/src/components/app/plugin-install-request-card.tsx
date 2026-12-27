import { useContext, useRef, useState, type ReactNode } from "react";
import { Check, X } from "@/components/icons";
import { Button } from "@/components/ui/button";
import { PluginInstallDialog } from "@/components/app/customize/plugin-install-dialog";
import { useAttachmentEnv } from "@/lib/attachment-env";
import {
  PluginRequestAgentContext, answerPluginRequest, installedNotToldOf, rememberInstalledNotTold, rememberPluginRequest,
  settledPluginRequest, type PluginRequestReply, type PluginRequestSent,
} from "@/lib/plugin-install-request";
import type { TranscriptItem } from "@/lib/transcript";
import {
  parsePluginInstallInput, pluginInstallAnswerBody, pluginInstallSummary, sourceHost, type PluginInstallInput, type PluginInstallOutcome,
} from "@amadeus/chat-core/plugin-install-request";
import { t } from "@amadeus/chat-core/i18n";

// The model's request to install a plugin (RequestPluginInstall, H8.2-4). The address is the bot's proposal and the
// reason is its own words: both are shown as plain text, never as markup or links. "İncele…" opens the install
// window on that address, read-only; nothing is fetched before the person clicks it. Pending, the card is answered
// here; decided, it is a read-only summary; withdrawn (the turn ended), it says so.

const NOTE = t("Adresi bot önerdi; kurmadan önce içeriğini göreceksin.");
// H8.2-5b: the bot picked an entry of a list the person added; the list's name and address are the backend's.
const LISTED_NOTE = t("Eklentiyi bot önerdi; kurmadan önce içeriğini göreceksin.");

// The address in full, with its host picked out; it wraps, nothing is cut.
function Address({ source }: { source: string }) {
  const host = sourceHost(source);
  const at = host ? source.indexOf(host) : -1;
  return <p data-plugin-address="" className="font-mono text-[12px] leading-5 text-text-dim wrap-anywhere">
    {at < 0 ? source : <>{source.slice(0, at)}<strong data-plugin-host="" className="font-semibold text-foreground">{host}</strong>{source.slice(at + host.length)}</>}
  </p>;
}

function Request({ request }: { request: PluginInstallInput }) {
  const { source, reason, listed } = request;
  return <div className="space-y-2 px-4 py-2">
    {listed
      ? <div className="space-y-0.5" data-plugin-listed="">
        <p data-plugin-name="" className="text-[13px] leading-5 font-medium text-foreground wrap-anywhere">{listed.plugin}</p>
        {listed.marketplace && <p data-plugin-list-name="" className="text-[12px] leading-4 text-text-dim wrap-anywhere">{t("Liste: {marketplace}", { marketplace: listed.marketplace })}</p>}
        {listed.marketplaceSource && <Address source={listed.marketplaceSource} />}
      </div>
      : <Address source={source} />}
    {reason && <div className="space-y-0.5">
      <p className="text-[12px] font-medium text-text-dim">{t("Botun gerekçesi")}</p>
      <p data-plugin-reason="" className="text-[13px] leading-5 text-foreground wrap-anywhere whitespace-pre-wrap">{reason}</p>
    </div>}
  </div>;
}

function CardShell({ status, children }: { status?: { icon: ReactNode; text: string }; children: ReactNode }) {
  return <section data-plugin-request-card="" aria-label={t("Eklenti kurulum isteği")}
    className="w-full min-w-0 rounded-lg border border-panel-border bg-surface-raised">
    <div className="flex items-center px-4 pt-3 text-[12px] font-medium text-text-dim">
      <span>{t("Bot bir eklenti kurmak istiyor")}</span>
      {status && <span className="ml-auto flex items-center gap-1" role="status">{status.icon}{status.text}</span>}
    </div>
    {children}
  </section>;
}

function outcomeLine(outcome: PluginInstallOutcome | null, gone: boolean) {
  if (gone) return { icon: null, text: t("İstek iptal edildi") };
  if (!outcome) return { icon: null, text: t("Yanıt bekleniyor") };
  if (outcome.status === "declined") return { icon: <X aria-hidden="true" size={13} className="text-text-dim" />, text: t("Vazgeçildi") };
  const text = outcome.status === "already_installed"
    ? t("Zaten kurulu{part}{part2}", { part: outcome.name ? `: ${outcome.name}` : "", part2: outcome.active ? "" : t(" (kapalı)") })
    : `${t("Kuruldu")}${outcome.name ? `: ${outcome.name}` : ""}`;
  return { icon: <Check aria-hidden="true" size={13} className="text-success" />, text };
}

/** A finished request read back from the saved transcript (the RequestPluginInstall tool item). */
export function PluginInstallToolPanel({ item }: { item: TranscriptItem }) {
  const summary = pluginInstallSummary(item);
  if (!summary) return null;
  return <CardShell status={outcomeLine(summary.outcome, false)}>
    <Request request={summary} />
  </CardShell>;
}

function sentOutcome(sent: PluginRequestSent | null): PluginInstallOutcome | null {
  if (!sent || "gone" in sent) return null;
  if ("dismissed" in sent) return { status: "declined", note: "" };
  return { status: "installed", name: "", skills: [], commands: [], assignedToThisAgent: false, note: "" };
}

/** The live request card. */
export function PluginInstallRequestCard({ item }: { item: TranscriptItem }) {
  const env = useAttachmentEnv();
  const agent = useContext(PluginRequestAgentContext);
  const approvalId = item.approvalId ?? "";
  const request = parsePluginInstallInput(item.input);
  const [sent, setSent] = useState<PluginRequestSent | null>(() => settledPluginRequest(approvalId));
  // A plugin that is installed while the answer did not get through: only the answer is retried.
  const [notTold, setNotTold] = useState<string | null>(() => installedNotToldOf(approvalId));
  const [reviewing, setReviewing] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const inFlight = useRef(false);

  const decided = pluginInstallSummary(item)?.outcome ?? null;
  const gone = item.decision === "canceled" || (!decided && sent !== null && "gone" in sent);
  const outcome = decided ?? sentOutcome(sent);
  if (!request) return null;
  // The window outlives the answer: it still has the install's result (and any skill that could not be added) to say.
  const dialog = <PluginInstallDialog onInstalled={async () => {}} onOpenChange={setReviewing} open={reviewing}
    request={{
      source: request.source, env, agent, onInstalled: ({ pluginId }) => installed(pluginId),
      ...(request.listed ? { listed: { marketplace_id: request.listed.marketplaceId, plugin: request.listed.plugin } } : {}),
    }} />;
  if (outcome || gone) {
    // Same tree shape as the live card, so the open window is not remounted (and does not inspect again).
    return <><CardShell status={outcomeLine(outcome, gone)}><Request request={request} /></CardShell>{dialog}</>;
  }

  const send = async (reply: PluginRequestReply) => {
    // A second click while the first is on its way would be a second answer.
    if (inFlight.current) return;
    inFlight.current = true;
    setBusy(true); setError(null);
    try {
      const result = await answerPluginRequest(approvalId, reply, env);
      const next: PluginRequestSent = result === "gone" ? { gone: true } : "installed" in reply ? { installed: reply.installed.plugin_id } : { dismissed: true };
      rememberPluginRequest(approvalId, next);
      setSent(next);
      setNotTold(null);
    } catch (failure) {
      setError(failure instanceof Error && failure.message ? failure.message : t("Cevap gönderilemedi. Yeniden dene."));
    }
    inFlight.current = false;
    setBusy(false);
  };

  const installed = (pluginId: string) => {
    rememberInstalledNotTold(approvalId, pluginId);
    setNotTold(pluginId);
    void send(pluginInstallAnswerBody({ pluginId }));
  };

  return <><CardShell>
    <Request request={request} />
    <div className="space-y-2 px-4 pb-3">
      <p className="text-[12px] leading-4 text-text-dim">{request.listed ? LISTED_NOTE : NOTE}</p>
      {notTold !== null && <p className="text-[12px] leading-4 text-foreground" role="status">{t("Kuruldu; bota bildirilemedi.")}</p>}
      {error && <p className="text-[12px] leading-4 text-error" role="alert">{error}</p>}
      <div className="flex flex-wrap items-center gap-2">
        {notTold !== null
          ? <Button className="text-[12px]" disabled={busy} onClick={() => { void send(pluginInstallAnswerBody({ pluginId: notTold })); }} type="button">{t("Yeniden dene")}</Button>
          : <Button className="text-[12px]" disabled={busy} onClick={() => setReviewing(true)} type="button">{t("İncele…")}</Button>}
        {/* Also while the answer cannot get through: the turn must not wait for good. */}
        <Button className="text-[12px]" disabled={busy} onClick={() => { void send(pluginInstallAnswerBody("dismiss")); }} type="button" variant="ghost">{notTold !== null ? t("Bildirmeden kapat") : t("Vazgeç")}</Button>
      </div>
    </div>
  </CardShell>{dialog}</>;
}
