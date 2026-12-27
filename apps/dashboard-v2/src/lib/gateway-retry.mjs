import { t } from "@amadeus/chat-core/i18n";
const DEFAULT_RETRY_DELAYS_MS = [1_000, 2_000, 4_000, 8_000];

export function isTemporaryGatewayError(error) {
  const status = error && typeof error === "object" ? error.status : undefined;
  return status === 0 || (Number.isInteger(status) && status >= 500 && status <= 599);
}

export async function retryGatewayRequest(request, {
  onGatewayReady,
  onWaiting = () => {},
  retryDelaysMs = DEFAULT_RETRY_DELAYS_MS,
  shouldRetry = isTemporaryGatewayError,
  signal,
} = {}) {
  let unlisten;
  let retryTimer;
  let wakeRetry;
  let gatewayReady = false;
  const onReady = () => {
    gatewayReady = true;
    wakeRetry?.();
  };

  const waitForRetry = (delay) => new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(signal.reason ?? new Error(t("Gateway isteği iptal edildi.")));
      return;
    }
    if (gatewayReady) {
      gatewayReady = false;
      resolve();
      return;
    }

    let settled = false;
    const finish = (error) => {
      if (settled) return;
      settled = true;
      clearTimeout(retryTimer);
      signal?.removeEventListener("abort", onAbort);
      wakeRetry = undefined;
      if (error) reject(error);
      else resolve();
    };
    const onAbort = () => finish(signal.reason ?? new Error(t("Gateway isteği iptal edildi.")));
    retryTimer = setTimeout(() => finish(), delay);
    wakeRetry = () => {
      gatewayReady = false;
      finish();
    };
    signal?.addEventListener("abort", onAbort, { once: true });
  });

  try {
    if (onGatewayReady) unlisten = await onGatewayReady(onReady);
    let retryIndex = 0;
    while (true) {
      if (signal?.aborted) throw signal.reason ?? new Error(t("Gateway isteği iptal edildi."));
      try {
        return await request();
      } catch (error) {
        if (signal?.aborted) throw signal.reason ?? error;
        if (!shouldRetry(error)) throw error;
        onWaiting(error);
        const delayIndex = Math.min(retryIndex, retryDelaysMs.length - 1);
        const delay = retryDelaysMs.length === 0 ? 0 : retryDelaysMs[delayIndex];
        retryIndex += 1;
        await waitForRetry(delay);
      }
    }
  } finally {
    clearTimeout(retryTimer);
    if (unlisten) unlisten();
  }
}
