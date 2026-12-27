import { UnauthorizedException } from '@nestjs/common';
import { VaultConfigService } from './vault-config.service';
import { TokenStoreService } from './token-store.service';

describe('VaultConfigService', () => {
  let tokenStore: jest.Mocked<TokenStoreService>;
  let service: VaultConfigService;
  let fetchMock: jest.Mock;

  beforeEach(() => {
    tokenStore = { save: jest.fn(), read: jest.fn(), clear: jest.fn() } as unknown as jest.Mocked<TokenStoreService>;
    service = new VaultConfigService(tokenStore);
    fetchMock = jest.fn();
    global.fetch = fetchMock as unknown as typeof fetch;
    delete process.env.AMADEUS_GATEWAY_URL;
    delete process.env.AMADEUS_GATEWAY_TOKEN;
  });

  it('throws if GitHub is not connected yet', async () => {
    tokenStore.read.mockReturnValue(null);
    await expect(service.selectRepo('example-owner/pilot-vault')).rejects.toBeInstanceOf(UnauthorizedException);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('posts the repo URL and token to the gateway, no auth header when unset', async () => {
    tokenStore.read.mockReturnValue({ access_token: 'ghu_abc', token_type: 'bearer', scope: 'repo', created_at: 'now' });
    fetchMock.mockResolvedValue({ ok: true, text: async () => '' });

    await service.selectRepo('example-owner/pilot-vault');

    expect(fetchMock).toHaveBeenCalledWith(
      'http://localhost:8080/v1/config/vault',
      expect.objectContaining({
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ repo_url: 'https://github.com/example-owner/pilot-vault.git', oauth_token: 'ghu_abc' }),
      }),
    );
  });

  it('sends a bearer auth header and uses a custom gateway URL when configured', async () => {
    process.env.AMADEUS_GATEWAY_URL = 'https://gateway.example.com';
    process.env.AMADEUS_GATEWAY_TOKEN = 'gw-secret';
    tokenStore.read.mockReturnValue({ access_token: 'ghu_abc', token_type: 'bearer', scope: 'repo', created_at: 'now' });
    fetchMock.mockResolvedValue({ ok: true, text: async () => '' });

    await service.selectRepo('example-owner/pilot-vault');

    expect(fetchMock).toHaveBeenCalledWith(
      'https://gateway.example.com/v1/config/vault',
      expect.objectContaining({ headers: { 'Content-Type': 'application/json', Authorization: 'Bearer gw-secret' } }),
    );
  });

  it('throws when the gateway rejects the request', async () => {
    tokenStore.read.mockReturnValue({ access_token: 'ghu_abc', token_type: 'bearer', scope: 'repo', created_at: 'now' });
    fetchMock.mockResolvedValue({ ok: false, status: 401, text: async () => 'missing or invalid bearer token' });

    await expect(service.selectRepo('example-owner/pilot-vault')).rejects.toThrow('Gateway rejected vault config (401)');
  });

  it('status() fetches the gateway vault config status', async () => {
    fetchMock.mockResolvedValue({ ok: true, json: async () => ({ configured: true, repo_url: 'https://github.com/example-owner/pilot-vault.git' }) });

    const result = await service.status();

    expect(fetchMock).toHaveBeenCalledWith('http://localhost:8080/v1/config/vault', { headers: {} });
    expect(result).toEqual({ configured: true, repo_url: 'https://github.com/example-owner/pilot-vault.git' });
  });

  it('status() throws when the gateway rejects the request', async () => {
    fetchMock.mockResolvedValue({ ok: false, status: 500, text: async () => 'boom' });

    await expect(service.status()).rejects.toThrow('Gateway rejected vault status (500)');
  });
});
