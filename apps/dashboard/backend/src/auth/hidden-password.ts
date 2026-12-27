import { emitKeypressEvents, type Key } from 'node:readline';
import type { ReadStream, WriteStream } from 'node:tty';

export function readHiddenPassword(
  prompt: string,
  input: ReadStream = process.stdin,
  output: WriteStream = process.stdout,
): Promise<string> {
  if (!input.isTTY || !output.isTTY) {
    return Promise.reject(
      new Error('Şifre yalnızca etkileşimli bir TTY üzerinden girilebilir.'),
    );
  }
  return new Promise((resolve, reject) => {
    const wasRaw = input.isRaw;
    let password = '';
    const finish = (error?: Error) => {
      input.off('keypress', onKey);
      input.off('end', onEnd);
      input.off('error', onError);
      input.setRawMode(wasRaw);
      input.pause();
      output.write('\n');
      if (error) reject(error);
      else resolve(password);
      password = '';
    };
    const onEnd = () => finish(new Error('Şifre girişi kesildi.'));
    const onError = () => finish(new Error('TTY okunamadı.'));
    const onKey = (text: string | undefined, key: Key) => {
      if (key.ctrl && (key.name === 'c' || key.name === 'd')) {
        finish(new Error('İşlem iptal edildi.'));
      } else if (key.name === 'return' || key.name === 'enter') {
        finish();
      } else if (key.name === 'backspace') {
        password = Array.from(password).slice(0, -1).join('');
      } else if (
        text &&
        !key.ctrl &&
        !key.meta &&
        !/[\x00-\x1f\x7f]/.test(text)
      ) {
        password += text;
      }
    };
    emitKeypressEvents(input);
    input.setRawMode(true);
    input.on('keypress', onKey);
    input.once('end', onEnd);
    input.once('error', onError);
    output.write(prompt);
    input.resume();
  });
}
