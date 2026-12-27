import { chunkText } from './chunk-text';

describe('chunkText', () => {
  it('keeps short text in one chunk', () => {
    expect(chunkText('Kısa içerik')).toEqual(['Kısa içerik']);
  });

  it('overlaps chunks for long text', () => {
    const chunks = chunkText('a'.repeat(2500));

    expect(chunks).toHaveLength(3);
    expect(chunks[0]).toHaveLength(1200);
    expect(chunks[1]).toHaveLength(1200);
    expect(chunks[0].slice(-150)).toBe(chunks[1].slice(0, 150));
    expect(chunks[1].slice(-150)).toBe(chunks[2].slice(0, 150));
  });

  it('keeps a standalone Markdown heading with the paragraph that follows it', () => {
    expect(chunkText('# Başlık\n\nAçıklama metni')).toEqual(['# Başlık\nAçıklama metni']);
  });

  it('returns no chunks for empty text', () => {
    expect(chunkText('')).toEqual([]);
    expect(chunkText(' \n\n  ')).toEqual([]);
  });
});
