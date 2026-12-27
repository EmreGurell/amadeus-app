import assert from 'node:assert/strict';
import test from 'node:test';
import { createHttpDeviceEnrollmentRepository } from './http-device-enrollment-repository.ts';

test('device enrollment exchanges the short code without exposing token input', async () => {
  const fetcher = (async (_url: string | URL | Request, init?: RequestInit) => {
    assert.deepEqual(JSON.parse(String(init?.body)), { code: 'ABCD2345', name: 'Ada iPhone', platform: 'ios' });
    return response({ device: { id: '0123456789abcdef' }, token: 'amd_synthetic' });
  }) as typeof fetch;
  const repo = createHttpDeviceEnrollmentRepository(fetcher);

  const enrolled = await repo.enroll({ platform: 'ios', baseUrl: 'https://amadeus.example.com/', code: 'abcd2345', name: 'Ada iPhone' });

  assert.deepEqual(enrolled, {
    baseUrl: 'https://amadeus.example.com',
    deviceToken: 'amd_synthetic',
    sessionId: 'mobile-0123456789abcdef',
  });
});

test('a non-ok response raises the server message', async () => {
  const fetcher = (async () => response({ message: 'kod süresi doldu' }, false, 410)) as typeof fetch;
  const repo = createHttpDeviceEnrollmentRepository(fetcher);

  await assert.rejects(
    () => repo.enroll({ platform: 'ios', baseUrl: 'https://amadeus.example.com', code: 'AAAAAAAA', name: 'iPhone' }),
    /kod süresi doldu/,
  );
});

function response(body: unknown, ok = true, status = 200): Response {
  return { ok, status, json: async () => body } as Response;
}

test('android enrollment sends the selected platform', async () => {
  const fetcher = (async (_url: unknown, init?: RequestInit) => {
    assert.equal(JSON.parse(String(init?.body)).platform, 'android');
    return response({ device: { id: 'synthetic-device' }, token: 'amd_synthetic' });
  }) as typeof fetch;
  await createHttpDeviceEnrollmentRepository(fetcher).enroll({
    platform: 'android', baseUrl: 'https://example.com', code: 'AAAAAAAA', name: 'Android',
  });
});
