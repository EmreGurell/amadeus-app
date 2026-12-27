import { Logger } from '@nestjs/common';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { extractText } from './extract-text';

describe('extractText', () => {
  it('extracts Turkish characters and separates PDF pages', async () => {
    const bytes = readFileSync(
      join(__dirname, '__fixtures__', 'turkish-text.pdf'),
    );
    const result = await extractText({ name: 'turkish-text.pdf', bytes });

    expect(bytes.byteLength).toBeLessThan(50 * 1024);
    expect(result.ok).toBe(true);
    if (!result.ok) return;
    expect(result.text).toContain('Türkçe karakterler: ç ğ ı İ ö ş ü');
    expect(result.text).toContain('Kayıt satırı 120');
    expect(result.text).toMatch(/\n\n/u);
  });

  it('returns the user-facing error for a malformed PDF', async () => {
    Logger.overrideLogger(false);
    try {
      const result = await extractText({
        name: 'broken.pdf',
        bytes: Buffer.from('not a PDF'),
      });

      expect(result).toEqual({ ok: false, error: 'PDF okunamadı' });
    } finally {
      Logger.overrideLogger(new Logger());
    }
  });

  it('returns the no-text error for a PDF with no extractable text', async () => {
    const bytes = readFileSync(join(__dirname, '__fixtures__', 'empty-page.pdf'));
    const result = await extractText({ name: 'empty-page.pdf', bytes });

    expect(result).toEqual({ ok: false, error: 'PDF içinde metin bulunamadı' });
  });
});
