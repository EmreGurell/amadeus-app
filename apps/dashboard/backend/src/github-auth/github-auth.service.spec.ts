import { GithubAuthService } from './github-auth.service';
import { TokenStoreService } from './token-store.service';

function jsonResponse(body: unknown, ok = true) {
  return { ok, status: ok ? 200 : 400, json: async () => body } as Response;
}

describe('GithubAuthService', () => {
  let tokenStore: jest.Mocked<TokenStoreService>;
  let service: GithubAuthService;
  let fetchMock: jest.Mock;

  beforeEach(() => {
    process.env.GITHUB_OAUTH_CLIENT_ID = 'test-client';
    process.env.GITHUB_OAUTH_CLIENT_SECRET = 'test-secret';
    tokenStore = { save: jest.fn(), read: jest.fn(), clear: jest.fn() } as unknown as jest.Mocked<TokenStoreService>;
    service = new GithubAuthService(tokenStore);
    fetchMock = jest.fn();
    global.fetch = fetchMock as unknown as typeof fetch;
  });

  afterEach(() => {
    delete process.env.GITHUB_OAUTH_CLIENT_ID;
    delete process.env.GITHUB_OAUTH_CLIENT_SECRET;
    jest.restoreAllMocks();
  });

  it('pollStatus returns not_started before startDeviceFlow is called', async () => {
    await expect(service.pollStatus()).resolves.toEqual({ status: 'not_started' });
  });

  it('startDeviceFlow returns the public device-flow fields', async () => {
    fetchMock.mockResolvedValueOnce(
      jsonResponse({ device_code: 'dc_123', user_code: 'ABCD-1234', verification_uri: 'https://github.com/login/device', expires_in: 900, interval: 5 }),
    );

    const result = await service.startDeviceFlow();

    expect(result).toEqual({ userCode: 'ABCD-1234', verificationUri: 'https://github.com/login/device', expiresIn: 900, intervalSec: 5 });
  });

  it('pollStatus reports pending on authorization_pending and never calls tokenStore.save', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonResponse({ device_code: 'dc_123', user_code: 'X', verification_uri: 'u', expires_in: 900, interval: 0 }))
      .mockResolvedValueOnce(jsonResponse({ error: 'authorization_pending' }));

    await service.startDeviceFlow();
    await expect(service.pollStatus()).resolves.toEqual({ status: 'pending' });
    expect(tokenStore.save).not.toHaveBeenCalled();
  });

  it('pollStatus saves the token and reports complete on success', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonResponse({ device_code: 'dc_123', user_code: 'X', verification_uri: 'u', expires_in: 900, interval: 0 }))
      .mockResolvedValueOnce(jsonResponse({ access_token: 'ghu_abc', token_type: 'bearer', scope: 'repo' }));

    await service.startDeviceFlow();
    await expect(service.pollStatus()).resolves.toEqual({ status: 'complete' });

    expect(tokenStore.save).toHaveBeenCalledWith(
      expect.objectContaining({ access_token: 'ghu_abc', token_type: 'bearer', scope: 'repo' }),
    );
  });

  it('pollStatus reports expired once the device code TTL has passed', async () => {
    jest.useFakeTimers().setSystemTime(new Date('2026-08-20T00:00:00.000Z'));
    fetchMock.mockResolvedValueOnce(jsonResponse({ device_code: 'dc_123', user_code: 'X', verification_uri: 'u', expires_in: 1, interval: 0 }));
    await service.startDeviceFlow();

    jest.setSystemTime(new Date('2026-08-20T00:00:02.000Z'));
    await expect(service.pollStatus()).resolves.toEqual({ status: 'expired' });
    jest.useRealTimers();
  });

  it('startDeviceFlow throws if the GitHub request fails', async () => {
    fetchMock.mockResolvedValueOnce(jsonResponse({}, false));
    await expect(service.startDeviceFlow()).rejects.toThrow('GitHub device code request failed');
  });

  it('isConnected reflects whether a token is stored', () => {
    tokenStore.read.mockReturnValueOnce(null);
    expect(service.isConnected()).toBe(false);

    tokenStore.read.mockReturnValueOnce({ access_token: 'x', token_type: 'bearer', scope: 'repo', created_at: 'now' });
    expect(service.isConnected()).toBe(true);
  });
});
