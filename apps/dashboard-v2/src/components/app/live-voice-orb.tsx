// Visual engine derived from thinking-orbs, MIT © Jakub Antalik.
import { useEffect, useRef, useState, type RefObject } from "react";
import { MODE_DRAWS, resolvePreset, type OrbState } from "thinking-orbs/engine";
import {
  advanceOrbClock,
  createOrbClock,
  pauseOrbClock,
} from "@/lib/live-voice-orb-clock.mjs";
import type { OrbClock } from "@/lib/live-voice-orb-clock.mjs";
import { prefersReducedMotion, watchReducedMotion } from "@/lib/general-preferences";
import { t } from "@amadeus/chat-core/i18n";

interface LiveVoiceOrbProps {
  level: number;
  speaking: boolean;
  userSpeaking: boolean;
}

const ORB_DESIGN_SIZE = 64;
const ORB_DISPLAY_SIZE = 88;
const MAX_DEVICE_PIXEL_RATIO = 2;

function elementThemeIsDark(element: HTMLElement | null): boolean {
  let current = element;
  while (current) {
    const theme = current.dataset.theme;
    if (theme === "dark") return true;
    if (theme === "light") return false;
    if (current.classList.contains("dark")) return true;
    if (current.classList.contains("light")) return false;
    current = current.parentElement;
  }
  return typeof window.matchMedia === "undefined"
    || window.matchMedia("(prefers-color-scheme: dark)").matches;
}

function useOrbTheme(hostRef: RefObject<HTMLDivElement | null>): boolean {
  const [dark, setDark] = useState(true);

  useEffect(() => {
    const updateTheme = () => setDark(elementThemeIsDark(hostRef.current));
    const observer = new MutationObserver(updateTheme);
    const colorScheme = window.matchMedia("(prefers-color-scheme: dark)");

    observer.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ["class", "data-theme"],
      subtree: true,
    });
    colorScheme.addEventListener("change", updateTheme);
    updateTheme();

    return () => {
      observer.disconnect();
      colorScheme.removeEventListener("change", updateTheme);
    };
  }, [hostRef]);

  return dark;
}

function useReducedMotion(): boolean {
  const [reduced, setReduced] = useState(prefersReducedMotion);
  useEffect(() => {
    return watchReducedMotion(setReduced);
  }, []);
  return reduced;
}

function prepareOrbCanvas(canvas: HTMLCanvasElement): CanvasRenderingContext2D | null {
  const devicePixelRatio = Math.min(MAX_DEVICE_PIXEL_RATIO, window.devicePixelRatio || 1);
  canvas.width = Math.round(ORB_DISPLAY_SIZE * devicePixelRatio);
  canvas.height = Math.round(ORB_DISPLAY_SIZE * devicePixelRatio);
  return canvas.getContext("2d");
}

function createOrbRenderer(
  canvas: HTMLCanvasElement,
  context: CanvasRenderingContext2D,
  preset: ReturnType<typeof resolvePreset>,
  dark: boolean,
): (time: number) => void {
  const draw = MODE_DRAWS[preset.mode];
  return (time) => {
    const scale = canvas.width / ORB_DESIGN_SIZE;
    context.setTransform(scale, 0, 0, scale, 0, 0);
    context.clearRect(0, 0, ORB_DESIGN_SIZE, ORB_DESIGN_SIZE);
    draw(context, ORB_DESIGN_SIZE, time, dark, preset.opts);
  };
}

function createOrbFrameLoop(
  clockRef: { current: OrbClock },
  targetLevelRef: RefObject<number>,
  baseSpeed: number,
  render: (time: number) => void,
): { start: () => void; stop: () => void } {
  let frameRequest = 0;
  let running = false;
  const stop = () => {
    if (running) cancelAnimationFrame(frameRequest);
    running = false;
    clockRef.current = pauseOrbClock(clockRef.current);
  };
  const frame = (timestampMs: number) => {
    if (!running) return;
    clockRef.current = advanceOrbClock(clockRef.current, timestampMs, targetLevelRef.current, baseSpeed);
    render(clockRef.current.elapsedSeconds);
    frameRequest = requestAnimationFrame(frame);
  };
  const start = () => {
    if (running) return;
    running = true;
    frameRequest = requestAnimationFrame(frame);
  };
  return { start, stop };
}

function watchOrbVisibility(
  canvas: HTMLCanvasElement,
  start: () => void,
  stop: () => void,
): () => void {
  let visible = typeof IntersectionObserver === "undefined";
  const updateRunning = () => {
    if (visible && document.visibilityState !== "hidden") start();
    else stop();
  };
  const observer = typeof IntersectionObserver === "undefined" ? null
    : new IntersectionObserver(([entry]) => {
      visible = entry.isIntersecting;
      updateRunning();
    });
  observer?.observe(canvas);
  document.addEventListener("visibilitychange", updateRunning);
  updateRunning();

  return () => {
    stop();
    observer?.disconnect();
    document.removeEventListener("visibilitychange", updateRunning);
  };
}

function startOrbAnimation(
  canvas: HTMLCanvasElement | null,
  state: OrbState,
  dark: boolean,
  reducedMotion: boolean,
  targetLevelRef: RefObject<number>,
  clockRef: { current: OrbClock },
): (() => void) | undefined {
  if (!canvas) return;
  const context = prepareOrbCanvas(canvas);
  if (!context) return;

  const preset = resolvePreset(state, ORB_DESIGN_SIZE);
  const render = createOrbRenderer(canvas, context, preset, dark);
  if (reducedMotion) {
    render(0.6);
    return;
  }

  const animation = createOrbFrameLoop(clockRef, targetLevelRef, preset.speed, render);
  render(clockRef.current.elapsedSeconds);
  return watchOrbVisibility(canvas, animation.start, animation.stop);
}

function useVoiceOrbAnimation(
  canvasRef: RefObject<HTMLCanvasElement | null>,
  state: OrbState,
  level: number,
  dark: boolean,
  reducedMotion: boolean,
): void {
  const targetLevel = Number.isFinite(level) ? Math.min(1, Math.max(0, level)) : 0;
  const targetLevelRef = useRef(targetLevel);
  const clockRef = useRef(createOrbClock());
  targetLevelRef.current = targetLevel;

  useEffect(() => startOrbAnimation(
    canvasRef.current,
    state,
    dark,
    reducedMotion,
    targetLevelRef,
    clockRef,
  ), [canvasRef, dark, reducedMotion, state]);
}

export function LiveVoiceOrb({ level, speaking, userSpeaking }: LiveVoiceOrbProps) {
  const hostRef = useRef<HTMLDivElement>(null);
  const canvasRef = useRef<HTMLCanvasElement>(null);
  const dark = useOrbTheme(hostRef);
  const reducedMotion = useReducedMotion();
  const state: OrbState = speaking ? "composing" : "listening";
  useVoiceOrbAnimation(canvasRef, state, level, dark, reducedMotion);

  return <div ref={hostRef} className="mx-auto flex h-[126px] w-full max-w-[780px] items-center justify-center text-foreground"
    role="img" aria-label={speaking ? t("Asistanın ses seviyesi") : userSpeaking ? t("Mikrofon seviyesi") : t("Canlı ses beklemede")}>
    <canvas ref={canvasRef} className="size-[88px]" aria-hidden="true" />
  </div>;
}
