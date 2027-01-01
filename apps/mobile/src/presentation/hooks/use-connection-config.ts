import { useSyncExternalStore } from 'react';
import type { Place } from '../../domain/places.ts';
import { connections } from '../container.ts';
import { unregisterPush } from '../push.ts';

// `config`: undefined = still reading the keychain, null = unpaired, otherwise the connection of the asked place (by
// default the one the drawer is set to). A computer that is no longer paired reads as undefined: it has no screen.
export function useConnectionConfig(place?: Place) {
  const { server, mac, macConfig, active } = useSyncExternalStore(connections.subscribe, connections.get);
  const config = server && (place ?? active) === 'mac' ? macConfig ?? undefined : server;

  async function forget(): Promise<void> {
    // While the token still authorizes the request: the server stops waking a phone that left.
    if (server) await unregisterPush(server);
    await connections.forgetServer();
  }

  return { config, server, mac, macConfig, active, forget };
}
