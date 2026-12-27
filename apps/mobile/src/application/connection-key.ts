import type { MobileConnectionConfig } from '../domain/entities.ts';

// Which paired server an answer belongs to (its address and the device token it was read with). Kept in memory only, as
// a map key; never logged or shown. Another server's catalogs, accounts or brand list are not this one's.
export const connectionKey = (config: MobileConnectionConfig): string => `${config.baseUrl}\u0000${config.deviceToken}`;
