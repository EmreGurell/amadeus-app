// React Native's AbortSignal polyfill has no throwIfAborted(), and Hermes has no DOMException.
export function throwIfAborted(signal?: AbortSignal): void {
  if (!signal?.aborted) return;
  if (signal.reason !== undefined) throw signal.reason;
  const error = new Error('İptal edildi');
  error.name = 'AbortError';
  throw error;
}
