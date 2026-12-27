import { prefersReducedMotion, watchReducedMotion } from "@/lib/general-preferences";
import type { ChatBackgroundScene } from "@/lib/chat-background";
import { mix } from "./grid";
import { AsciiRenderer } from "./renderer";

const FRAME_MS = 50;
// Beside another app the scene only needs to stay alive.
const UNFOCUSED_FRAME_MS = 125;
// Drawing takes at most a tenth of the time: a heavy scene or a slow machine gets fewer frames.
const COST_SHARE = 10;
const RESIZE_SETTLE_MS = 120;

export interface SceneState {
  // The agent is working: the scene picks up speed.
  working: boolean;
  // There is a conversation to read: the light behind the text column drops.
  conversation: boolean;
  // Percent.
  brightness: number;
  textWidth?: number;
}

export interface ScenePlayer { refresh: () => void; stop: () => void }

// Plays a scene on a canvas that fills its parent; the parent's content box is the text column. Nothing is drawn while
// the window or the chat is hidden, and one still frame is drawn when motion is reduced.
export function playScene(canvas: HTMLCanvasElement, scene: ChatBackgroundScene, readState: () => SceneState): ScenePlayer {
  const host = canvas.parentElement!;
  const renderer = new AsciiRenderer(canvas, scene);
  let width = 0, height = 0, laidOut = false;
  let frameTimer = 0, frame = 0, resizeTimer = 0, last = 0, cost = 0;

  const paint = (seconds: number) => {
    const { working, conversation, brightness } = readState();
    renderer.setBrightness(brightness / 100);
    renderer.render(seconds, { working, dimmed: conversation });
  };
  const cancel = () => {
    window.clearTimeout(frameTimer);
    window.cancelAnimationFrame(frame);
  };
  const play = () => {
    cancel();
    if (!laidOut || document.hidden) return;
    if (prefersReducedMotion()) {
      renderer.settle(readState().conversation);
      paint(0);
      return;
    }
    const tick = (now: number) => {
      const started = performance.now();
      paint(Math.min(.3, (now - last) / 1000));
      last = now;
      cost = mix(cost, performance.now() - started, .1);
      frameTimer = window.setTimeout(() => { frame = window.requestAnimationFrame(tick); },
        Math.max(document.hasFocus() ? FRAME_MS : UNFOCUSED_FRAME_MS, Math.min(250, cost * COST_SHARE)));
    };
    last = performance.now();
    frame = window.requestAnimationFrame(tick);
  };
  const layOut = () => {
    renderer.resize(width, height);
    if (!laidOut) renderer.settle(readState().conversation);
    laidOut = true;
    play();
  };

  const observer = new ResizeObserver(([entry]) => {
    const box = entry.contentRect, textWidth = Math.min(box.width, readState().textWidth ?? box.width);
    renderer.setTextColumn({ left: box.left + (box.width - textWidth) / 2, width: textWidth });
    const nextWidth = host.clientWidth, nextHeight = host.clientHeight;
    if (nextWidth === 0 || nextHeight === 0) {
      window.clearTimeout(resizeTimer);
      laidOut = false;
      width = height = 0;
      cancel();
    } else if (nextWidth !== width || nextHeight !== height) {
      width = nextWidth;
      height = nextHeight;
      window.clearTimeout(resizeTimer);
      // Until a drag settles, the canvas stretches the frame it has.
      if (laidOut) resizeTimer = window.setTimeout(layOut, RESIZE_SETTLE_MS);
      else layOut();
    } else if (laidOut && prefersReducedMotion()) play();
  });
  observer.observe(host);
  document.addEventListener("visibilitychange", play);
  const unwatchMotion = watchReducedMotion(play);

  return {
    refresh: () => { if (prefersReducedMotion()) play(); },
    stop: () => {
      cancel();
      window.clearTimeout(resizeTimer);
      observer.disconnect();
      document.removeEventListener("visibilitychange", play);
      unwatchMotion();
    },
  };
}
