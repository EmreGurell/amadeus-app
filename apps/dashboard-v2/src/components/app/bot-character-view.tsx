import { useEffect, useLayoutEffect, useRef, useState, type RefObject } from "react";
import type { BotCharacter } from "@/lib/bot-character";
import { characterPicture, drawCharacter, knownPicture, whenFree } from "@/lib/bot-character-gl";
import { idlePose, STILL } from "@/lib/bot-character-model";
import { prefersReducedMotion, watchReducedMotion } from "@/lib/general-preferences";

const FRAME_MS = 1000 / 30;

function useInView(element: RefObject<Element | null>): boolean {
  const [inView, setInView] = useState(true);
  useLayoutEffect(() => {
    if (!element.current || typeof IntersectionObserver === "undefined") return;
    const observer = new IntersectionObserver((entries) => setInView(entries.at(-1)!.isIntersecting));
    observer.observe(element.current);
    return () => observer.disconnect();
  }, [element]);
  return inView;
}

function useReducedMotion(): boolean {
  const [reduced, setReduced] = useState(prefersReducedMotion);
  useEffect(() => watchReducedMotion(setReduced), []);
  return reduced;
}

interface Props { character: BotCharacter; size: number; label: string }

/** Where there is no WebGL2: its colour and its eyes. */
function FlatCharacter({ character: { colors, eyes }, size, label }: Props) {
  return <svg aria-label={label} className="block" height={size} role="img" viewBox="-1.2 -1.2 2.4 2.4" width={size}>
    <circle fill={colors.body} r="1" />
    {[-1, 1].map((side) => <ellipse cx={side * eyes.gap} cy={-eyes.y} fill={colors.eyes} key={side} rx={eyes.width} ry={eyes.height} />)}
  </svg>;
}

function StillCharacter({ character, size, label }: Props) {
  // null: it cannot be drawn. undefined: not drawn yet.
  const [made, setMade] = useState<{ character: BotCharacter; picture: string | null }>();
  const picture = made?.character === character ? made.picture : knownPicture(character, size);
  useEffect(() => {
    if (knownPicture(character, size) !== undefined) return;
    return whenFree(() => setMade({ character, picture: characterPicture(character, size) }));
  }, [character, size]);
  if (picture === null) return <FlatCharacter character={character} label={label} size={size} />;
  // While a changed character is drawn the one before stays.
  const shown = picture ?? made?.picture;
  return shown ? <img alt={label} className="block" draggable={false} height={size} src={shown} width={size} />
    : <span aria-label={label} className="block" role="img" style={{ width: size, height: size }} />;
}

function LiveCharacter({ character, size, label }: Props) {
  const canvas = useRef<HTMLCanvasElement>(null);
  const [flat, setFlat] = useState(false);
  const inView = useInView(canvas);
  const playing = !useReducedMotion() && inView && !flat;
  const clock = useRef(0);
  const px = Math.round(size * (globalThis.devicePixelRatio || 1));

  // Read inside the loop, so editing a character in the studio does not restart its motion.
  const latest = useRef(character);
  useLayoutEffect(() => {
    latest.current = character;
    const context = canvas.current?.getContext("2d");
    if (!context || !drawCharacter(context, character, playing ? idlePose(clock.current) : STILL)) setFlat(true);
  }, [character, playing, px]);
  useEffect(() => {
    const context = canvas.current?.getContext("2d");
    if (!playing || !context) return;
    let frame = 0;
    let last = 0;
    const tick = (now: number) => {
      frame = requestAnimationFrame(tick);
      if (last !== 0 && now - last < FRAME_MS - 2) return;
      // A tab that slept does not jump ahead.
      clock.current += last === 0 ? 0 : Math.min(now - last, 100);
      last = now;
      drawCharacter(context, latest.current, idlePose(clock.current));
    };
    frame = requestAnimationFrame(tick);
    return () => cancelAnimationFrame(frame);
  }, [playing, px]);

  if (flat) return <FlatCharacter character={character} label={label} size={size} />;
  return <canvas aria-label={label} className="block" height={px} ref={canvas} role="img" style={{ width: size, height: size }} width={px} />;
}

// A long chat draws one avatar per turn, so a character is a picture unless its caller asks for motion; one in motion
// rests while it is scrolled out of view.
export function BotCharacterView({ animated = false, ...props }: Props & { animated?: boolean }) {
  return animated ? <LiveCharacter {...props} /> : <StillCharacter {...props} />;
}
