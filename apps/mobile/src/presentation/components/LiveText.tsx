import { useEffect, useRef, useState, type ReactNode } from 'react';
import { nextReveal, REVEAL_TICK_MS, revealedText, revealStep } from '../reveal-text.ts';
import { MarkdownText } from './MarkdownText.tsx';
import { useStill } from './Motion.tsx';

/** An answer's text. `live`: it came while the reader looks on, so it is written out; what follows it waits until then. */
export function LiveText({ text, live = false, after, onWritten }: { text: string; live?: boolean; after?: ReactNode; onWritten?: () => void }) {
  const still = useStill();
  const [shown, setShown] = useState(live ? 0 : text.length);
  // Once written out it stays so; a live text that grows goes on from where it was.
  const writing = useRef(live);
  const whole = !writing.current || still || shown >= text.length;
  useEffect(() => {
    if (!writing.current) return undefined;
    if (still) { setShown(text.length); return undefined; }
    let at = shown;
    const step = revealStep(text.length - at);
    const timer = setInterval(() => {
      at = nextReveal(text, at, step);
      setShown(at);
      if (at >= text.length) clearInterval(timer);
    }, REVEAL_TICK_MS);
    return () => clearInterval(timer);
  }, [text, still]);
  const told = useRef(onWritten);
  told.current = onWritten;
  // Scrolled away and back, it is simply there.
  useEffect(() => () => told.current?.(), []);
  return <>
    <MarkdownText text={whole ? text : revealedText(text, shown)} />
    {whole && after}
  </>;
}
