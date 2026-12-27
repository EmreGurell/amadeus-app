import { Square, X } from "@/components/icons";
import { useLayoutEffect, type ReactNode } from "react";
import { ArrowUpIcon, MicIcon } from "@/components/app/icons";
import { PromptInputButton, PromptInputFooter } from "@/components/ai-elements/prompt-input";
import { useDictation } from "@/hooks/use-dictation";
import { useVoiceDictationSupported } from "@/hooks/use-voice-dictation-support";
import { canFinishDictationAndSend, canSendDictationResult } from "@/lib/dictation-state.mjs";
import { t } from "@amadeus/chat-core/i18n";

interface DictationFooterProps {
  text: string;
  onTextChange: (text: string) => void;
  disabled: boolean;
  focused?: boolean;
  enabled?: boolean;
  sendDisabled?: boolean;
  scopeKey: string;
  onDictationStateChange: (pending: boolean, active: boolean, finishing: boolean) => void;
  footerClassName: string;
  onSend: (text: string) => void;
  children: (microphone: ReactNode) => ReactNode;
}

export function DictationFooter({ enabled = true, focused = true, text, onTextChange, disabled, sendDisabled = false, scopeKey, onDictationStateChange, footerClassName, onSend, children }: DictationFooterProps) {
  const dictation = useDictation({ text, onTextChange, disabled: disabled || !enabled, scopeKey });
  const dictationSupported = useVoiceDictationSupported(enabled);
  const finishCapture = dictation.finish;
  const cancelCapture = dictation.cancel;
  useLayoutEffect(() => {
    if (focused) return;
    if (dictation.active) void finishCapture();
    else if (dictation.pending) void cancelCapture();
  }, [focused, dictation.active, dictation.pending, finishCapture, cancelCapture]);
  useLayoutEffect(() => {
    onDictationStateChange(dictation.pending, dictation.active, dictation.finishing);
  }, [dictation.pending, dictation.active, dictation.finishing, onDictationStateChange]);
  useLayoutEffect(() => () => onDictationStateChange(false, false, false), [onDictationStateChange]);
  const microphone = <PromptInputButton aria-label={t("Mikrofon")} className="text-muted-foreground"
    disabled={disabled || dictation.pending || dictation.finishing}
    onClick={() => { void dictation.start(); }}><MicIcon /></PromptInputButton>;

  const sendDictation = async () => {
    const finished = await dictation.finish();
    if (!finished || !canSendDictationResult(finished.text, finished.incomplete)
      || !dictation.claimFinishedSessionForSend(finished)) return;
    onSend(finished.text);
  };

  return <>
    <PromptInputFooter className={footerClassName}>
      {dictation.active ? <div className="flex w-full min-w-0 items-center gap-4 px-1">
        <button type="button" aria-label={t("Dikteyi iptal et")} disabled={dictation.finishing && !dictation.transcribing} onClick={() => { void dictation.cancel(); }}
          className="flex size-8 shrink-0 items-center justify-center rounded-full text-muted-foreground hover:text-foreground disabled:opacity-50">
          <X aria-hidden="true" size={16} strokeWidth={1.5} />
        </button>
        {dictation.transcribing
          ? <div aria-live="polite" className="flex h-9 min-w-0 flex-1 items-center justify-center text-xs text-text-dim" role="status">{t("Yazıya dökülüyor…")}</div>
          : dictation.installing
          ? <div className="flex h-9 min-w-0 flex-1 items-center justify-center text-xs text-muted-foreground">{t("Dil paketi indiriliyor…")}</div>
          : <div className="flex h-9 min-w-0 flex-1 items-center justify-center gap-[9px] overflow-hidden" role="img" aria-label={t("Mikrofon seviyesi")}>
            {dictation.levels.map((level, index) => level <= 0.035
              ? <span aria-hidden="true" className="size-[3px] shrink-0 rounded-full bg-muted-foreground/50" key={index} />
              : <span aria-hidden="true" className="w-[2px] shrink-0 rounded-full bg-foreground" key={index}
                style={{ height: `${Math.max(3, Math.round(level * 24))}px` }} />)}
          </div>}
        <button type="button" aria-label={t("Dikteyi durdur")} disabled={dictation.finishing}
          onClick={() => { void dictation.finish(); }}
          className="flex size-9 shrink-0 items-center justify-center rounded-xl bg-surface text-foreground disabled:opacity-50">
          <Square aria-hidden="true" size={14} strokeWidth={1.5} />
        </button>
        <button type="button" aria-label={t("Dikteyi bitir ve gönder")}
          disabled={!canFinishDictationAndSend(dictation.active, disabled, sendDisabled, dictation.finishing)}
          onClick={() => { void sendDictation(); }}
          className="flex size-9 shrink-0 items-center justify-center rounded-full bg-foreground text-composer-ink disabled:opacity-40">
          <ArrowUpIcon />
        </button>
      </div> : children(enabled && dictationSupported ? microphone : null)}
    </PromptInputFooter>
    {dictation.error && <PromptInputFooter className="justify-start px-4 pt-0 pb-2 text-xs text-error" role="alert">
      {dictation.error}
    </PromptInputFooter>}
    {dictation.warning && <PromptInputFooter className="justify-start px-4 pt-0 pb-2 text-xs text-warning" role="alert">
      {dictation.warning}
    </PromptInputFooter>}
    {dictation.fallbackNotice && <PromptInputFooter className="justify-start px-4 pt-0 pb-2 text-xs text-text-dim" role="status">
      {dictation.fallbackNotice}
    </PromptInputFooter>}
  </>;
}
