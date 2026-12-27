import { mkdtempSync, rmSync, existsSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createDb } from '../db/client';
import { AuditService } from './audit.service';
import { AuthService } from './auth.service';
import { readHiddenPassword } from './hidden-password';
import { resetPasswordCli } from './reset-password.cli';

jest.mock('./hidden-password', () => ({ readHiddenPassword: jest.fn() }));

describe('password recovery CLI', () => {
  let directory: string;
  let path: string;
  const previousPath = process.env.AMADEUS_DASHBOARD_DB_PATH;
  const inputTTY = Object.getOwnPropertyDescriptor(process.stdin, 'isTTY');
  const outputTTY = Object.getOwnPropertyDescriptor(process.stdout, 'isTTY');
  const credentials = { username: 'owner', password: 'initial test password' };

  beforeEach(() => {
    directory = mkdtempSync(join(tmpdir(), 'amadeus-recovery-'));
    path = join(directory, 'dashboard.db');
    process.env.AMADEUS_DASHBOARD_DB_PATH = path;
    Object.defineProperty(process.stdin, 'isTTY', {
      value: true,
      configurable: true,
    });
    Object.defineProperty(process.stdout, 'isTTY', {
      value: true,
      configurable: true,
    });
    jest.mocked(readHiddenPassword).mockReset();
  });

  afterEach(() => {
    if (previousPath === undefined)
      delete process.env.AMADEUS_DASHBOARD_DB_PATH;
    else process.env.AMADEUS_DASHBOARD_DB_PATH = previousPath;
    for (const [stream, descriptor] of [
      [process.stdin, inputTTY],
      [process.stdout, outputTTY],
    ] as const) {
      if (descriptor) Object.defineProperty(stream, 'isTTY', descriptor);
      else delete (stream as { isTTY?: boolean }).isTTY;
    }
    jest.restoreAllMocks();
    rmSync(directory, { recursive: true, force: true });
  });

  function seed() {
    const db = createDb(path);
    try {
      return new AuthService(db).setup(credentials);
    } finally {
      db.$client.close();
    }
  }

  it('resets an existing local database without printing the password or session', async () => {
    const original = seed();
    jest
      .mocked(readHiddenPassword)
      .mockResolvedValue('replacement test password');
    const output = jest.spyOn(process.stdout, 'write').mockReturnValue(true);
    await resetPasswordCli(['owner']);
    expect(output.mock.calls.map(([text]) => String(text)).join('')).toBe(
      'Şifre sıfırlandı; kullanıcının tüm oturumları iptal edildi.\n',
    );
    const db = createDb(path);
    try {
      const auth = new AuthService(db);
      // The CLI leaves a trace in the sign-in audit log, from "local".
      expect(
        new AuditService(db)
          .list(10)
          .events.find((event) => event.kind === 'password.reset'),
      ).toMatchObject({ source: 'local' });
      expect(auth.authenticateSessionToken(original.token)).toBeUndefined();
      expect(
        auth.login({ username: 'owner', password: 'replacement test password' })
          .user.id,
      ).toBe(original.user.id);
    } finally {
      db.$client.close();
    }
  });

  it('leaves credentials and sessions intact when confirmation does not match', async () => {
    const original = seed();
    jest
      .mocked(readHiddenPassword)
      .mockResolvedValueOnce('replacement test password')
      .mockResolvedValueOnce('different test password');
    await expect(resetPasswordCli(['owner'])).rejects.toThrow('eşleşmiyor');
    const db = createDb(path);
    try {
      const auth = new AuthService(db);
      expect(auth.authenticateSessionToken(original.token)?.kind).toBe('user');
      expect(auth.login(credentials).user.id).toBe(original.user.id);
    } finally {
      db.$client.close();
    }
  });

  it('refuses a missing database without creating it or prompting', async () => {
    await expect(resetPasswordCli(['owner'])).rejects.toThrow();
    expect(existsSync(path)).toBe(false);
    expect(readHiddenPassword).not.toHaveBeenCalled();
  });
});
