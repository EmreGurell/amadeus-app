import { spawnSync } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { leaves, parseMime } from '../../../test/parse-mime';
import { buildNewMime, buildReplyMime, decodeMimeWords, encodeHeaderValue, extractBody, parseSingleAddress, replySubject } from './mime';

describe('parseSingleAddress', () => {
  it('reads plain and bracketed forms and lowercases', () => {
    expect(parseSingleAddress('Bob <Bob@Example.COM>')).toEqual({ email: 'bob@example.com', name: 'Bob' });
    expect(parseSingleAddress('bob@example.com')).toEqual({ email: 'bob@example.com', name: '' });
  });

  it('takes the real address, not one inside the display name', () => {
    expect(parseSingleAddress('"x@brand.com" <evil@e.com>')?.email).toBe('evil@e.com');
    expect(parseSingleAddress('x@brand.com <evil@e.com>')?.email).toBe('evil@e.com');
    expect(parseSingleAddress('"Doe, John" <j@e.com>')?.email).toBe('j@e.com');
  });

  it('refuses several mailboxes, quoted-only and broken input', () => {
    expect(parseSingleAddress('a@e.com, b@e.com')).toBeNull();
    expect(parseSingleAddress('"a@e.com"')).toBeNull();
    expect(parseSingleAddress('<a@e.com> <b@e.com>')).toBeNull();
    expect(parseSingleAddress('A <a@e.com\r\nBcc: z@e.com>')).toBeNull();
    expect(parseSingleAddress('')).toBeNull();
  });

  it('decodes encoded-word display names', () => {
    expect(parseSingleAddress('=?UTF-8?B?w4dhxJ9sYQ==?= <c@e.com>')?.name).toBe('Çağla');
  });
});

describe('header encoding', () => {
  it('keeps ASCII and encodes non-ASCII as short folded UTF-8 words', () => {
    expect(encodeHeaderValue('Re: hello')).toBe('Re: hello');
    const encoded = encodeHeaderValue('Re: ' + 'Toplantı çağrısı '.repeat(8));
    for (const word of encoded.split('\r\n ')) {
      expect(word.length).toBeLessThanOrEqual(75);
      expect(word).toMatch(/^=\?UTF-8\?B\?[A-Za-z0-9+/=]+\?=$/);
    }
  });

  it('never lets a line break through', () => {
    expect(encodeHeaderValue('a\r\nBcc: x@e.com')).not.toMatch(/[\r\n]/);
    expect(replySubject('hi\r\nBcc: x@e.com')).not.toMatch(/[\r\n]/);
  });

  it('adds Re: once', () => {
    expect(replySubject('Plan')).toBe('Re: Plan');
    expect(replySubject('RE: Plan')).toBe('RE: Plan');
  });
});

describe('buildReplyMime', () => {
  it('writes a base64 UTF-8 body with CRLF headers only', () => {
    const mime = buildReplyMime({ to: 'a@e.com', subject: 'Re: x', inReplyTo: '<p@e>', references: ['<p@e>'], body: 'Merhaba çğ\nsatır' });
    const [head, body] = mime.split('\r\n\r\n');
    expect(head.split('\r\n')).toEqual(expect.arrayContaining(['To: a@e.com', 'In-Reply-To: <p@e>', 'Content-Transfer-Encoding: base64']));
    expect(head).not.toMatch(/\r\n(Cc|Bcc):/i);
    expect(Buffer.from(body.replace(/\r\n/g, ''), 'base64').toString('utf8')).toBe('Merhaba çğ\r\nsatır');
  });
});

describe('extractBody', () => {
  const data = (s: string) => Buffer.from(s).toString('base64url');
  it('prefers text/plain, falls back to reduced html, names attachments', () => {
    expect(extractBody({ parts: [{ mimeType: 'text/plain', body: { data: data('plain') } }, { mimeType: 'text/html', body: { data: data('<b>html</b>') } }] }).text).toBe('plain');
    const htmlOnly = extractBody({
      parts: [
        { mimeType: 'text/html', body: { data: data('<style>x{}</style><p>Hi&nbsp;you &amp; me</p><script>bad()</script>') } },
        { mimeType: 'application/pdf', filename: 'a.pdf', body: { attachmentId: 'x' } },
      ],
    });
    expect(htmlOnly.text).toBe('Hi you & me');
    expect(htmlOnly.attachments).toEqual(['a.pdf']);
  });
});

describe('buildNewMime', () => {
  const file = (name: string, mime: string, data: Buffer) => ({ name, mime, data });
  const png = file('küçük görsel.png', 'image/png', randomBytes(5000));
  const pdf = file('Şubat Raporu ığüşöç.pdf', 'application/pdf', randomBytes(300));
  const base = { to: 'hoca@okul.example', subject: 'Ödev: çağrı', body: 'Merhaba hocam,\nvideo ekte.\r\nSaygılar <b>&</b>', attachments: [], inline: [] };
  const crlfBody = 'Merhaba hocam,\r\nvideo ekte.\r\nSaygılar <b>&</b>';

  it('without files is one text/plain part, like a reply', () => {
    const mime = buildNewMime(base);
    const message = parseMime(mime);
    expect(message.children).toHaveLength(0);
    expect(message.type).toBe('text/plain');
    expect(message.params.charset.toLowerCase()).toBe('utf-8');
    expect(message.headers.to).toBe('hoca@okul.example');
    expect(decodeMimeWords(message.headers.subject)).toBe('Ödev: çağrı');
    expect(message.headers['mime-version']).toBe('1.0');
    expect(message.data.toString('utf8')).toBe(crlfBody);
    expect(mime.toString('latin1')).not.toMatch(/^(cc|bcc):/im);
  });

  it('attachments only: multipart/mixed holding the text and each file, byte for byte', () => {
    const message = parseMime(buildNewMime({ ...base, attachments: [pdf, png] }));
    expect(message.type).toBe('multipart/mixed');
    expect(message.children.map((c) => c.type)).toEqual(['text/plain', 'application/pdf', 'image/png']);
    expect(message.children[0].data.toString('utf8')).toBe(crlfBody);
    expect(message.children[1].data.equals(pdf.data)).toBe(true);
    expect(message.children[2].data.equals(png.data)).toBe(true);
    for (const part of message.children.slice(1)) expect(part.disposition).toBe('attachment');
    expect(message.children[1].filename).toBe(pdf.name);
    expect(message.children[2].filename).toBe(png.name);
    expect(message.children[1].typeName).toBe(pdf.name);
    expect(message.children[1].contentId).toBeUndefined();
  });

  it('pictures only: multipart/related with text/plain and escaped html alternatives, pictures by cid in order', () => {
    const second = file('ikinci.jpg', 'image/jpeg', randomBytes(777));
    const message = parseMime(buildNewMime({ ...base, inline: [png, second] }));
    expect(message.type).toBe('multipart/related');
    const [alternative, one, two] = message.children;
    expect(alternative.type).toBe('multipart/alternative');
    const [plain, html] = alternative.children;
    expect(plain.type).toBe('text/plain');
    expect(plain.data.toString('utf8')).toBe(crlfBody);
    expect(html.type).toBe('text/html');
    const markup = html.data.toString('utf8');
    expect(markup).toContain('Merhaba hocam,<br>video ekte.<br>Saygılar &lt;b&gt;&amp;&lt;/b&gt;');
    expect(markup).not.toContain('<b>');
    const cids = [one, two].map((p) => p.contentId!.replace(/^<|>$/g, ''));
    expect(cids[0]).not.toBe(cids[1]);
    const sources = [...markup.matchAll(/<img src="cid:([^"]+)"/g)].map((m) => m[1]);
    expect(sources).toEqual(cids);
    expect(markup.match(/max-width:100%/g)).toHaveLength(2);
    expect(markup.indexOf('Saygılar')).toBeLessThan(markup.indexOf('<img'));
    expect([one, two].map((p) => p.disposition)).toEqual(['inline', 'inline']);
    expect(one.data.equals(png.data)).toBe(true);
    expect(two.data.equals(second.data)).toBe(true);
    expect(one.filename).toBe(png.name);
  });

  it('pictures and attachments: mixed > related > alternative, with everything intact', () => {
    const message = parseMime(buildNewMime({ ...base, attachments: [pdf], inline: [png] }));
    expect(message.type).toBe('multipart/mixed');
    expect(message.children.map((c) => c.type)).toEqual(['multipart/related', 'application/pdf']);
    const related = message.children[0];
    expect(related.children.map((c) => c.type)).toEqual(['multipart/alternative', 'image/png']);
    expect(related.children[0].children.map((c) => c.type)).toEqual(['text/plain', 'text/html']);
    expect(related.children[1].data.equals(png.data)).toBe(true);
    expect(message.children[1].data.equals(pdf.data)).toBe(true);
  });

  it('carries a multi-megabyte binary through byte for byte, in 76-character CRLF lines', () => {
    const big = file('video.mp4', 'video/mp4', randomBytes(6_000_003));
    const bigToo = file('arşiv.zip', 'application/zip', Buffer.alloc(2_000_001, 0xff));
    const mime = buildNewMime({ ...base, attachments: [big, bigToo], inline: [png] });
    const message = parseMime(mime); // the parser enforces CRLF-only and base64 lines of at most 76 characters
    const [, video, archive] = message.children;
    expect(video.data.equals(big.data)).toBe(true);
    expect(archive.data.equals(bigToo.data)).toBe(true);
    expect(mime.length).toBeLessThan(Math.ceil((8_005_004 * 4) / 3) * (78 / 76) + 60_000);
  });

  it('encodes Turkish and awkward file names with RFC 2231 and RFC 2047, short and long', () => {
    const names = [
      'ışık çalışma öğrenci.pdf',
      'a "tırnaklı" \\ ad.pdf',
      `${'Çok uzun dosya adı İşğüöç '.repeat(8)}.pdf`.slice(0, 200),
      'sade ad.pdf',
    ];
    const attachments = names.map((name) => file(name, 'application/pdf', randomBytes(50)));
    const mime = buildNewMime({ ...base, attachments });
    const message = parseMime(mime);
    expect(message.children.slice(1).map((c) => c.filename)).toEqual(names);
    expect(message.children.slice(1).map((c) => c.typeName)).toEqual(names);
    const head = mime.toString('latin1');
    expect(head).toContain("filename*0*=UTF-8''%C4%B1%C5%9F"); // longer than one 48-character segment
    expect(head).toContain("filename*=UTF-8''a%20%22t%C4%B1rnakl"); // short: a single `filename*`
    expect(head).toMatch(/filename\*12\*=/);
    expect(head).toContain('filename="sade ad.pdf"');
    expect(head).toContain('filename="isik calisma ogrenci.pdf"');
    for (const line of head.split('\r\n')) if (!/^[A-Za-z0-9+/=]+$/.test(line)) expect(line.length).toBeLessThanOrEqual(78);
  });

  it('uses fresh random boundaries and content ids every time, and never lets a name or body break the structure', () => {
    const evil = file('a.png', 'image/png', Buffer.from('--amadeus-x\r\nContent-Type: text/plain\r\n\r\n'));
    const input = { ...base, subject: 'S', body: '--amadeus-abc\r\n.\r\nBcc: x@e.com', attachments: [evil], inline: [png] };
    const a = buildNewMime(input).toString('latin1');
    const b = buildNewMime(input).toString('latin1');
    const marks = (text: string) => [...text.matchAll(/boundary="([^"]+)"/g)].map((m) => m[1]);
    expect(new Set([...marks(a), ...marks(b)]).size).toBe(6);
    expect(a.match(/Content-ID: <([^>]+)>/)![1]).not.toBe(b.match(/Content-ID: <([^>]+)>/)![1]);
    const message = parseMime(Buffer.from(a, 'latin1'));
    expect(message.headers.bcc).toBeUndefined();
    expect(leaves(message)).toHaveLength(4);
    expect(message.children[1].data.equals(evil.data)).toBe(true);
  });

  // An independent reader: Python's email package must see the same names, bytes, subject and cid.
  const hasPython = spawnSync('python3', ['-c', 'import email']).status === 0;
  (hasPython ? it : it.skip)('is read the same by Python email (names, bytes, subject, cid)', () => {
    const names = ['ışık çalışma öğrenci.pdf', 'a "tırnaklı" ad.pdf', `${'Çok uzun dosya adı İşğüöç '.repeat(6)}.pdf`.slice(0, 150)];
    const attachments = names.map((name) => file(name, 'application/pdf', randomBytes(2000)));
    const picture = file('Fotoğraf çok.png', 'image/png', randomBytes(900));
    const mime = buildNewMime({ ...base, subject: 'Ödev: çağrı İŞĞ', attachments, inline: [picture] });
    const script = [
      'import email, json, sys',
      'from email import policy',
      'm = email.message_from_binary_file(sys.stdin.buffer, policy=policy.default)',
      'parts = [p for p in m.walk() if p.get_content_disposition() in ("attachment", "inline")]',
      'print(json.dumps({"subject": m["subject"], "defects": len(m.defects), "files": [[p.get_content_disposition(), p.get_filename(), p.get_content().hex(), p["content-id"]] for p in parts],',
      '  "html": m.get_body(preferencelist=("html",)).get_content(), "plain": m.get_body(preferencelist=("plain",)).get_content()}))',
    ].join('\n');
    const out = JSON.parse(spawnSync('python3', ['-I', '-c', script], { input: mime, maxBuffer: 1 << 24 }).stdout.toString('utf8'));
    expect(out.subject).toBe('Ödev: çağrı İŞĞ');
    expect(out.defects).toBe(0);
    expect(out.files.map((f: string[]) => [f[0], f[1], f[2]])).toEqual([
      ['inline', picture.name, picture.data.toString('hex')],
      ...attachments.map((a) => ['attachment', a.name, a.data.toString('hex')]),
    ]);
    expect(out.html).toContain(`cid:${out.files[0][3].replace(/^<|>$/g, '')}`);
    expect(out.plain).toContain('Merhaba hocam,');
  });

  it('keeps long subjects folded and free of line breaks', () => {
    const subject = 'Toplantı çağrısı '.repeat(11).slice(0, 200);
    const message = parseMime(buildNewMime({ ...base, subject }));
    expect(decodeMimeWords(message.headers.subject)).toBe(subject.trim());
  });
});
