// Shared by React overlay primitives and native browser controllers. No DOM scan.
type Listener = (blocked: boolean) => void | Promise<void>;
const listeners = new Set<Listener>();
let count = 0;
export const overlaysBlocked = () => count > 0;
export function subscribeOverlays(listener: Listener) {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}
export function acquireOverlay() {
  count++;
  const tasks = [...listeners].map(listener => listener(true));
  const pending = tasks.some(task => task instanceof Promise);
  const ready = Promise.all(tasks);
  let released = false;
  return { ready, pending, release() {
    if (released) return;
    released = true; count--;
    if (count === 0) for (const listener of listeners) void listener(false);
  } };
}
