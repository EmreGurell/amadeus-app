import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

// node:os's `homedir` isn't configurable under this Node/Jest combo
// (jest.spyOn throws "Cannot redefine property"), so mock the whole module
// instead and keep `tmpdir` real via requireActual.
jest.mock('node:os', () => ({
  ...jest.requireActual('node:os'),
  homedir: jest.fn(),
}));

import { homedir } from 'node:os';
import { TokenStoreService } from './token-store.service';

describe('TokenStoreService', () => {
  let tempHome: string;

  beforeEach(() => {
    tempHome = mkdtempSync(join(tmpdir(), 'amadeus-token-store-'));
    (homedir as jest.Mock).mockReturnValue(tempHome);
  });

  afterEach(() => {
    rmSync(tempHome, { recursive: true, force: true });
  });

  it('returns null when nothing has been saved', () => {
    const store = new TokenStoreService();
    expect(store.read()).toBeNull();
  });

  it('round-trips a saved token', () => {
    const store = new TokenStoreService();
    store.save({ access_token: 'ghu_test123', token_type: 'bearer', scope: 'repo', created_at: '2026-08-20T00:00:00.000Z' });

    const read = store.read();
    expect(read?.access_token).toBe('ghu_test123');
    expect(read?.scope).toBe('repo');
  });

  it('clears a saved token', () => {
    const store = new TokenStoreService();
    store.save({ access_token: 'ghu_test123', token_type: 'bearer', scope: 'repo', created_at: '2026-08-20T00:00:00.000Z' });
    store.clear();
    expect(store.read()).toBeNull();
  });
});
