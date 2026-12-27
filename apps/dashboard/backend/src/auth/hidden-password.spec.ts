import { PassThrough } from 'node:stream';
import type { ReadStream, WriteStream } from 'node:tty';
import { readHiddenPassword } from './hidden-password';
import { resetPasswordCli } from './reset-password.cli';

describe('local password input', () => {
  function tty() {
    const input = Object.assign(new PassThrough(), {
      isTTY: true,
      isRaw: false,
      setRawMode: jest.fn(),
    });
    const output = new PassThrough();
    Object.assign(output, { isTTY: true });
    let visible = '';
    output.on('data', (chunk) => {
      visible += chunk.toString();
    });
    return {
      input,
      output,
      visible: () => visible,
      read: () =>
        readHiddenPassword(
          'Password: ',
          input as unknown as ReadStream,
          output as unknown as WriteStream,
        ),
    };
  }

  it('never echoes the password and restores terminal mode', async () => {
    const t = tty();
    const result = t.read();
    t.input.write('hidden passworX\x7fd\r');
    await expect(result).resolves.toBe('hidden password');
    expect(t.visible()).toBe('Password: \n');
    expect(t.input.setRawMode.mock.calls).toEqual([[true], [false]]);
    expect(t.input.listenerCount('keypress')).toBe(0);
  });

  it.each(['\x03', '\x04'])(
    'cancels without exposing input and restores mode (%p)',
    async (cancel) => {
      const t = tty();
      const result = t.read();
      t.input.write(`hidden password${cancel}`);
      await expect(result).rejects.toThrow('iptal');
      expect(t.visible()).toBe('Password: \n');
      expect(t.input.setRawMode).toHaveBeenLastCalledWith(false);
    },
  );

  it('refuses redirected input', async () => {
    await expect(
      readHiddenPassword(
        'Password: ',
        new PassThrough() as unknown as ReadStream,
      ),
    ).rejects.toThrow('TTY');
  });

  it('rejects missing username or password argv before touching the database', async () => {
    await expect(resetPasswordCli([])).rejects.toThrow('Kullanım');
    await expect(
      resetPasswordCli(['owner', 'never-use-password-argv']),
    ).rejects.toThrow('Kullanım');
  });
});
