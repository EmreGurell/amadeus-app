import { appFetch } from './app-fetch.ts';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import type { PushTokenInput } from '../application/push-registration.ts';
import { authorizedDelete, authorizedRequest } from './http-client.ts';

// This phone's own APNs token on the paired server (DevicesController: PUT / DELETE devices/self/push-token).
export function createHttpPushTokenRepository(fetcher: typeof fetch = appFetch) {
  return {
    async put(config: MobileConnectionConfig, input: PushTokenInput): Promise<void> {
      await authorizedRequest<unknown>(config, '/devices/self/push-token', {
        method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(input),
      }, fetcher);
    },
    async remove(config: MobileConnectionConfig): Promise<void> {
      await authorizedDelete<unknown>(config, '/devices/self/push-token', fetcher);
    },
  };
}
