import type { DeviceEnrollmentInput, MobileConnectionConfig } from '../domain/entities.ts';
import type { ConnectionConfigStore, DeviceEnrollmentRepository } from '../domain/repositories.ts';

export interface PairDeviceUseCase {
  (input: DeviceEnrollmentInput): Promise<MobileConnectionConfig>;
}

export function createPairDeviceUseCase(
  enrollment: DeviceEnrollmentRepository,
  configStore: ConnectionConfigStore,
): PairDeviceUseCase {
  return async (input) => {
    const config = await enrollment.enroll(input);
    return configStore.save(config);
  };
}
