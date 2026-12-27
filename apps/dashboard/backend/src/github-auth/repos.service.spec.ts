import { UnauthorizedException } from '@nestjs/common';
import { ReposService } from './repos.service';
import { TokenStoreService, type StoredToken } from './token-store.service';

describe('ReposService', () => {
  const token: StoredToken = {
    access_token: 'expired-token',
    token_type: 'bearer',
    scope: 'repo',
    created_at: '2026-09-01T00:00:00.000Z',
  };

  afterEach(() => {
    jest.restoreAllMocks();
  });

  it('clears an invalid token and asks the client to reconnect', async () => {
    const tokenStore = {
      read: jest.fn().mockReturnValue(token),
      clear: jest.fn(),
    } as unknown as TokenStoreService;
    jest.spyOn(global, 'fetch').mockResolvedValue({ ok: false, status: 401 } as Response);

    await expect(new ReposService(tokenStore).list()).rejects.toBeInstanceOf(UnauthorizedException);
    expect(tokenStore.clear).toHaveBeenCalledTimes(1);
  });

  it('maps successful GitHub repo responses', async () => {
    const tokenStore = {
      read: jest.fn().mockReturnValue(token),
      clear: jest.fn(),
    } as unknown as TokenStoreService;
    jest.spyOn(global, 'fetch').mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => [{ full_name: 'example-owner/pilot-vault', html_url: 'https://github.com/example-owner/pilot-vault', private: true, updated_at: '2026-09-07T00:00:00Z' }],
    } as Response);

    await expect(new ReposService(tokenStore).list()).resolves.toEqual([{
      fullName: 'example-owner/pilot-vault',
      htmlUrl: 'https://github.com/example-owner/pilot-vault',
      private: true,
      updatedAt: '2026-09-07T00:00:00Z',
    }]);
    expect(tokenStore.clear).not.toHaveBeenCalled();
  });
});
