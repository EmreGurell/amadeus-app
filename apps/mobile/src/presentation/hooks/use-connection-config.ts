import { useEffect, useState } from 'react';
import type { MobileConnectionConfig } from '../../domain/entities.ts';
import { container } from '../container.ts';
import { unregisterPush } from '../push.ts';

// `undefined` = still reading the Keychain, `null` = read and unpaired,
// a config = paired. Screens under app/ branch on this three-state shape
// to decide whether to render a loading line, the pairing flow, or control.
export function useConnectionConfig() {
  const [config, setConfig] = useState<MobileConnectionConfig | null>();

  useEffect(() => {
    void container.connectionStore.load().then(setConfig);
  }, []);

  async function forget(): Promise<void> {
    // While the token still authorizes the request: the server stops waking a phone that left.
    if (config) await unregisterPush(config);
    await container.connectionStore.clear();
    setConfig(null);
  }

  return { config, setConfig, forget };
}
