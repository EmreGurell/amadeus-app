import { useCallback, useEffect, useState } from 'react';
import { checkGatewayCompat, type GatewayCheck } from '../../application/check-gateway-compat.ts';
import { fetchGatewayMeta } from '../../data/http-gateway-meta-repository.ts';
import { serverResumeCapability } from '../container.ts';
import type { MobileConnectionConfig } from '../../domain/entities.ts';

// null = not checked yet (or not paired). Re-runs when the pairing changes;
// retry() re-checks on demand (the block screen's button).
export function useGatewayCompat(config: MobileConnectionConfig | null | undefined) {
  const [check, setCheck] = useState<GatewayCheck | null>(null);
  const [busy, setBusy] = useState(false);
  const baseUrl = config?.baseUrl;
  const deviceToken = config?.deviceToken;
  const sessionId = config?.sessionId;

  const run = useCallback(async () => {
    if (!baseUrl || !deviceToken || sessionId === undefined) return;
    setBusy(true);
    try {
      const checked = await checkGatewayCompat(() => fetchGatewayMeta({ baseUrl, deviceToken, sessionId }));
      // The same meta says whether the server owns automatic resume (no second request).
      serverResumeCapability.note({ baseUrl, deviceToken, sessionId }, checked.status === 'reachable' ? checked.meta : null);
      setCheck(checked);
    }
    finally { setBusy(false); }
  }, [baseUrl, deviceToken, sessionId]);

  useEffect(() => { void run(); }, [run]);
  return { check, busy, retry: run };
}
