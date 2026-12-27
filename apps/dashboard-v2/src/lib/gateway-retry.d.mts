export function isTemporaryGatewayError(error: unknown): boolean;
export function retryGatewayRequest<T>(
  request: () => Promise<T>, options?: {
    onGatewayReady?: (callback: () => void) => Promise<() => void>;
    onWaiting?: (error: unknown) => void;
    retryDelaysMs?: number[];
    shouldRetry?: (error: unknown) => boolean;
    signal?: AbortSignal;
  },
): Promise<T>;
