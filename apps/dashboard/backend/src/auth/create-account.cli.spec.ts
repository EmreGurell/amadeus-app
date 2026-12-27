import { existsSync, mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { spawnSync } from 'node:child_process';
import { createDb } from '../db/client';
import { users } from '../db/schema';
import { AuditService } from './audit.service';
import { AuthService, verifyPassword } from './auth.service';
import { createAccountCli } from './create-account.cli';
import { readHiddenPassword } from './hidden-password';

jest.mock('./hidden-password', () => ({ readHiddenPassword: jest.fn() }));

describe('offline first-account CLI', () => {
  let directory: string;
  let path: string;
  const previousPath = process.env.AMADEUS_DASHBOARD_DB_PATH;
  const inputTTY = Object.getOwnPropertyDescriptor(process.stdin, 'isTTY');
  const outputTTY = Object.getOwnPropertyDescriptor(process.stdout, 'isTTY');
  const password = 'first account test password';

  function setTTY(input: boolean, output: boolean) {
    Object.defineProperty(process.stdin, 'isTTY', {
      value: input,
      configurable: true,
    });
    Object.defineProperty(process.stdout, 'isTTY', {
      value: output,
      configurable: true,
    });
  }

  function accounts() {
    const db = createDb(path);
    try {
      return db.select().from(users).all();
    } finally {
      db.$client.close();
    }
  }

  beforeEach(() => {
    directory = mkdtempSync(join(tmpdir(), 'amadeus-create-account-'));
    path = join(directory, 'dashboard.db');
    process.env.AMADEUS_DASHBOARD_DB_PATH = path;
    setTTY(true, true);
    jest.mocked(readHiddenPassword).mockReset().mockResolvedValue(password);
    createDb(path).$client.close();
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

  it('creates the first account in a local file and prints only a safe success message', async () => {
    const output = jest.spyOn(process.stdout, 'write').mockReturnValue(true);
    const errors = jest.spyOn(process.stderr, 'write').mockReturnValue(true);
    await createAccountCli(['Owner']);
    expect(readHiddenPassword).toHaveBeenCalledTimes(2);
    expect(output.mock.calls.map(([text]) => String(text)).join('')).toBe(
      'İlk hesap oluşturuldu; giriş yapabilirsiniz.\n',
    );
    expect(errors).not.toHaveBeenCalled();
    const rows = accounts();
    expect(rows).toHaveLength(1);
    expect(rows[0].username).toBe('owner');
    expect(rows[0].password_hash).not.toContain(password);
    expect(verifyPassword(password, rows[0].password_hash)).toBe(true);
    const db = createDb(path);
    try {
      expect(
        new AuditService(db).list(10).events.map((event) => event.kind),
      ).toEqual(['account.created']);
      expect(
        new AuthService(db).login({ username: 'owner', password }).user.id,
      ).toBe(rows[0].id);
    } finally {
      db.$client.close();
    }
  });

  it.each(['owner', 'another-owner'])(
    'refuses another setup for %s without changing the existing account',
    async (username) => {
      jest.spyOn(process.stdout, 'write').mockReturnValue(true);
      await createAccountCli(['owner']);
      const original = accounts();
      jest.mocked(readHiddenPassword).mockClear();
      await expect(createAccountCli([username])).rejects.toThrow('zaten');
      expect(readHiddenPassword).not.toHaveBeenCalled();
      expect(accounts()).toEqual(original);
    },
  );

  it.each([
    ['short', 'short', 'en az'],
    ['x'.repeat(257), 'x'.repeat(257), 'en az'],
    [password, 'different test password', 'eşleşmiyor'],
  ])(
    'rejects invalid or mismatched passwords without creating an account (%#)',
    async (first, repeat, message) => {
      const output = jest.spyOn(process.stdout, 'write').mockReturnValue(true);
      const errors = jest.spyOn(process.stderr, 'write').mockReturnValue(true);
      jest
        .mocked(readHiddenPassword)
        .mockResolvedValueOnce(first)
        .mockResolvedValueOnce(repeat);
      await expect(createAccountCli(['owner'])).rejects.toThrow(message);
      expect(accounts()).toEqual([]);
      expect(output).not.toHaveBeenCalled();
      expect(errors).not.toHaveBeenCalled();
    },
  );

  it.each([
    [false, true],
    [true, false],
    [false, false],
  ])(
    'rejects non-TTY input/output (%s, %s) before prompting',
    async (input, output) => {
      setTTY(input, output);
      await expect(createAccountCli(['owner'])).rejects.toThrow('TTY');
      expect(readHiddenPassword).not.toHaveBeenCalled();
      expect(accounts()).toEqual([]);
    },
  );

  it.each([[], ['owner', 'never-use-password-argv'], ['!invalid'], ['a']])(
    'rejects missing, invalid or extra arguments (%#)',
    async (...args) => {
      await expect(createAccountCli(args)).rejects.toThrow('Kullanım');
      expect(readHiddenPassword).not.toHaveBeenCalled();
      expect(accounts()).toEqual([]);
    },
  );

  it('refuses a missing database without creating it or prompting', async () => {
    const missingPath = join(directory, 'missing.db');
    process.env.AMADEUS_DASHBOARD_DB_PATH = missingPath;
    await expect(createAccountCli(['owner'])).rejects.toThrow();
    expect(existsSync(missingPath)).toBe(false);
    expect(readHiddenPassword).not.toHaveBeenCalled();
  });

  it('rechecks account existence after prompting to prevent concurrent setup', async () => {
    jest.mocked(readHiddenPassword).mockImplementationOnce(async () => {
      const db = createDb(path);
      try {
        new AuthService(db).setup({ username: 'other-owner', password });
      } finally {
        db.$client.close();
      }
      return password;
    });
    await expect(createAccountCli(['owner'])).rejects.toThrow('zaten');
    expect(accounts().map((row) => row.username)).toEqual(['other-owner']);
  });

  it('the executable refuses piped passwords and sanitizes its error output', () => {
    const result = spawnSync(
      process.execPath,
      [
        '-r',
        'ts-node/register',
        join(__dirname, 'create-account.cli.ts'),
        'owner',
      ],
      {
        input: `${password}\n${password}\n`,
        encoding: 'utf8',
        env: { ...process.env, AMADEUS_DASHBOARD_DB_PATH: path },
      },
    );
    expect(result.status).toBe(1);
    expect(result.stdout).toBe('');
    expect(result.stderr).toContain('Hesap oluşturulamadı.');
    expect(result.stderr).not.toContain(password);
    expect(result.stderr).not.toContain(path);
    expect(accounts()).toEqual([]);
  });
});
