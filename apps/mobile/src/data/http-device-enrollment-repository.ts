import { appFetch } from './app-fetch.ts';
import { assertSecureServerUrl } from '../domain/validation.ts';
import type { DeviceEnrollmentInput, MobileConnectionConfig } from '../domain/entities.ts';
import type { DeviceEnrollmentRepository } from '../domain/repositories.ts';

// Wire shape from apps/dashboard/backend's DevicesController#enroll -
// the public (@PublicRoute) short-code exchange, no bearer token sent or
// received back to the caller other than the freshly minted device token.
interface EnrollmentResponseDto {
  device: { id: string };
  token: string;
  message?: string;
}

export function createHttpDeviceEnrollmentRepository(fetcher: typeof fetch = appFetch): DeviceEnrollmentRepository {
  return {
    async enroll(input: DeviceEnrollmentInput): Promise<MobileConnectionConfig> {
      const baseUrl = assertSecureServerUrl(input.baseUrl);
      const response = await fetcher(`${baseUrl}/devices/enroll`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ code: input.code.trim().toUpperCase(), name: input.name.trim(), platform: input.platform }),
      });
      const body = (await response.json()) as EnrollmentResponseDto;
      if (!response.ok) throw new Error(body.message ?? `Eşleştirme başarısız: ${response.status}`);
      if (!body.token?.startsWith('amd_') || !body.device?.id) {
        throw new Error('Sunucu geçersiz eşleştirme yanıtı verdi');
      }
      return { baseUrl, deviceToken: body.token, sessionId: `mobile-${body.device.id}` };
    },
  };
}
