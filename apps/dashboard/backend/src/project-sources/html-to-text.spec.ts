import { htmlToText } from './html-to-text';

describe('htmlToText', () => {
  it('extracts title and useful text while removing scripts, comments, and utility sections', () => {
    const result = htmlToText(`
      <!-- private comment -->
      <title>Belge &amp; başlık</title>
      <nav>Menüde aranan sözcük</nav>
      <main>
        <h1>İlk başlık</h1>
        <p>Merhaba <a href="https://ignored.example">dünya</a>.</p>
        <script>window.secret = "hidden";</script>
        <style>.hidden { color: red }</style>
        <noscript>kapalı metin</noscript>
        <svg><text>ikon</text></svg>
        <template>şablon</template>
        <iframe>gömülü içerik</iframe>
        <form>arama formu</form>
        <aside>yan bilgi</aside>
        <footer>altbilgi</footer>
        <ul><li>bir</li><li>iki &amp; üç</li></ul>
      </main>
      <p>main dışında metin</p>
    `);

    expect(result.title).toBe('Belge & başlık');
    expect(result.text).toContain('# İlk başlık');
    expect(result.text).toContain('Merhaba dünya.');
    expect(result.text).toContain('- bir');
    expect(result.text).toContain('- iki & üç');
    for (const omitted of [
      'private comment',
      'Menüde aranan',
      'window.secret',
      '.hidden',
      'kapalı metin',
      'ikon',
      'şablon',
      'gömülü içerik',
      'arama formu',
      'yan bilgi',
      'altbilgi',
      'main dışında',
    ]) {
      expect(result.text).not.toContain(omitted);
    }
  });

  it('uses the first h1 when title is missing and decodes named and numeric entities', () => {
    const result = htmlToText('<h1>Çalışma &copy; &#305; &#x130;</h1><p>A&nbsp;B &mdash; C</p>');
    expect(result.title).toBe('Çalışma © ı İ');
    expect(result.text).toContain('# Çalışma © ı İ');
    expect(result.text).toContain('A B — C');
  });

  it('falls back to full document content when there is no main or article', () => {
    const result = htmlToText('<header>üst</header><p>gövde</p><nav>nav</nav><footer>alt</footer>');
    expect(result.text).toContain('üst');
    expect(result.text).toContain('gövde');
    expect(result.text).not.toContain('nav');
    expect(result.text).not.toContain('alt');
  });

  it('handles a large flat document without recursion or regex backtracking', () => {
    const html = `<article>${'<p>Uzun &amp; satır</p>'.repeat(100_000)}</article>`;
    const result = htmlToText(html);
    expect(result.text.length).toBeGreaterThan(1_000_000);
    expect(result.text.startsWith('Uzun & satır')).toBe(true);
    expect(result.text).not.toContain('&amp;');
  });

  it('decodes a megabyte of unterminated ampersands within a bounded time', () => {
    const ampersands = '&'.repeat(1_024 * 1_024);
    const started = performance.now();
    const result = htmlToText(`<article>${ampersands}</article>`);

    expect(result.text).toBe(ampersands);
    expect(performance.now() - started).toBeLessThan(1_000);
  });
});
