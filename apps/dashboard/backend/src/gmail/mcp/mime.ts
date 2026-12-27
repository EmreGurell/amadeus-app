// Mail parsing and building helpers for the Gmail MCP server. Pure functions apart from random boundaries.

import { randomBytes } from 'node:crypto';

export type Address = { email: string; name: string };
export type GmailHeader = { name?: string; value?: string };
export type GmailPart = {
  mimeType?: string;
  filename?: string;
  headers?: GmailHeader[];
  body?: { data?: string; size?: number; attachmentId?: string };
  parts?: GmailPart[];
};

const ADDR_SPEC = /^[A-Za-z0-9.!#$%&'*+/=?^_`{|}~-]+@[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?$/;

export function isEmailAddress(value: string): boolean {
  return value.length <= 254 && ADDR_SPEC.test(value) && value.indexOf('@') === value.lastIndexOf('@');
}

export function header(headers: GmailHeader[] | undefined, name: string): string {
  const wanted = name.toLowerCase();
  const found = (headers ?? []).find((h) => h.name?.toLowerCase() === wanted && typeof h.value === 'string');
  return found?.value?.trim() ?? '';
}

// Parses a header holding exactly one mailbox. Quoted strings and comments are
// masked first so an address inside a display name can never be mistaken for
// the real one. Anything with several mailboxes or odd syntax returns null.
export function parseSingleAddress(raw: string): Address | null {
  const text = raw.trim();
  if (!text || /[\r\n]/.test(text)) return null;
  let outside = '';
  let quoted = '';
  let inQuote = false;
  let comment = 0;
  for (let i = 0; i < text.length; i++) {
    const ch = text[i];
    if (inQuote) {
      if (ch === '\\' && i + 1 < text.length) {
        quoted += text[++i];
      } else if (ch === '"') {
        inQuote = false;
        outside += '\u0000';
      } else {
        quoted += ch;
      }
    } else if (comment > 0) {
      if (ch === '\\') i++;
      else if (ch === '(') comment++;
      else if (ch === ')') comment--;
    } else if (ch === '"') {
      inQuote = true;
    } else if (ch === '(') {
      comment = 1;
    } else {
      outside += ch;
    }
  }
  if (inQuote || comment > 0) return null;
  if (/[,;]/.test(outside)) return null;
  const open = outside.indexOf('<');
  let spec: string;
  let namePart: string;
  if (open >= 0) {
    const close = outside.indexOf('>', open);
    if (close < 0 || outside.indexOf('<', open + 1) >= 0 || outside.indexOf('>', close + 1) >= 0) return null;
    spec = outside.slice(open + 1, close).trim();
    namePart = outside.slice(0, open).trim();
  } else {
    if (outside.includes('\u0000')) return null;
    spec = outside.trim();
    namePart = '';
  }
  if (!isEmailAddress(spec)) return null;
  const name = namePart.includes('\u0000') ? quoted : namePart;
  return { email: spec.toLowerCase(), name: decodeMimeWords(name.trim()) };
}

export function decodeMimeWords(value: string): string {
  const joined = value.replace(/(=\?[^?]+\?[bBqQ]\?[^?]*\?=)\s+(?==\?)/g, '$1');
  return joined.replace(/=\?([^?]+)\?([bBqQ])\?([^?]*)\?=/g, (whole, charset: string, enc: string, text: string) => {
    try {
      const bytes =
        enc.toLowerCase() === 'b'
          ? Buffer.from(text, 'base64')
          : Buffer.from(
              text.replace(/_/g, ' ').replace(/=([0-9A-Fa-f]{2})/g, (_m, h: string) => String.fromCharCode(parseInt(h, 16))),
              'latin1',
            );
      return new TextDecoder(charset).decode(bytes);
    } catch {
      return whole;
    }
  });
}

// RFC 2047 encoding for a header value. ASCII passes through; everything else
// becomes folded UTF-8 base64 encoded-words of at most 75 characters each.
export function encodeHeaderValue(value: string): string {
  const clean = stripControl(value);
  return /^[\x20-\x7e]*$/.test(clean) ? clean : encodeWords(clean);
}

function encodeWords(clean: string, maxBytes = 45): string {
  const words: string[] = [];
  let chunk = '';
  for (const ch of clean) {
    if (Buffer.byteLength(chunk + ch, 'utf8') > maxBytes) {
      words.push(chunk);
      chunk = '';
    }
    chunk += ch;
  }
  if (chunk) words.push(chunk);
  return words.map((w) => `=?UTF-8?B?${Buffer.from(w, 'utf8').toString('base64')}?=`).join('\r\n ');
}

// C0 and C1 controls, DEL and the Unicode line/paragraph separators.
export const CONTROL_CHARS = /[\u0000-\u001f\u007f-\u009f\p{Zl}\p{Zp}]/u;
// Characters that make text look different from what it is: direction overrides everywhere, and in a subject or a
// file name also the ones that show nothing at all. The approval card must read exactly like the mail.
export const BIDI_CHARS = /[\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]/u;
export const HIDDEN_CHARS = /\p{Cf}/u;

export function stripControl(value: string): string {
  return value.replace(/[\u0000-\u001f\u007f\u2028\u2029]+/g, ' ').trim();
}

export function base64UrlDecode(data: string): Buffer {
  return Buffer.from(data.replace(/-/g, '+').replace(/_/g, '/'), 'base64');
}

export function base64UrlEncode(data: Buffer): string {
  return data.toString('base64').replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

const ENTITIES: Record<string, string> = { amp: '&', lt: '<', gt: '>', quot: '"', apos: "'", nbsp: ' ' };

export function htmlToText(html: string): string {
  return html
    .replace(/<(script|style|head)[\s\S]*?<\/\1>/gi, '')
    .replace(/<br\s*\/?>/gi, '\n')
    .replace(/<\/(p|div|tr|li|h[1-6]|table)>/gi, '\n')
    .replace(/<[^>]*>/g, '')
    .replace(/&(#x[0-9a-f]+|#\d+|[a-z]+);/gi, (whole, ent: string) => {
      if (ent[0] === '#') {
        const code = ent[1].toLowerCase() === 'x' ? parseInt(ent.slice(2), 16) : parseInt(ent.slice(1), 10);
        return Number.isFinite(code) && code > 0 && code < 0x110000 ? String.fromCodePoint(code) : whole;
      }
      return ENTITIES[ent.toLowerCase()] ?? whole;
    })
    .replace(/[ \t]+\n/g, '\n')
    .replace(/\n{3,}/g, '\n\n')
    .trim();
}

function collect(part: GmailPart, plain: string[], html: string[], files: string[]): void {
  if (part.filename) {
    files.push(stripControl(part.filename));
  } else if (part.body?.data) {
    const text = base64UrlDecode(part.body.data).toString('utf8');
    if (part.mimeType === 'text/plain') plain.push(text);
    else if (part.mimeType === 'text/html') html.push(text);
  }
  for (const child of part.parts ?? []) collect(child, plain, html, files);
}

export function extractBody(payload: GmailPart | undefined): { text: string; attachments: string[] } {
  const plain: string[] = [];
  const html: string[] = [];
  const files: string[] = [];
  if (payload) collect(payload, plain, html, files);
  const text = plain.length > 0 ? plain.join('\n') : html.map(htmlToText).join('\n');
  return { text: text.trim(), attachments: files };
}

// Message-IDs go back into In-Reply-To/References, so only well-formed
// <id> tokens survive; anything else from the original mail is dropped.
export function messageIdTokens(value: string): string[] {
  return value.match(/<[^<>\s\u0000-\u001f]{1,200}>/g) ?? [];
}

export function buildReplyMime(input: {
  to: string;
  subject: string;
  inReplyTo: string;
  references: string[];
  body: string;
}): string {
  const lines = [
    `To: ${input.to}`,
    `Subject: ${encodeHeaderValue(input.subject)}`,
  ];
  if (input.inReplyTo) lines.push(`In-Reply-To: ${input.inReplyTo}`);
  if (input.references.length > 0) lines.push(`References: ${input.references.join(' ')}`);
  lines.push('MIME-Version: 1.0', 'Content-Type: text/plain; charset="UTF-8"', 'Content-Transfer-Encoding: base64');
  const crlfBody = input.body.replace(/\r\n|\r|\n/g, '\r\n');
  const encoded = Buffer.from(crlfBody, 'utf8').toString('base64').replace(/(.{76})/g, '$1\r\n');
  return `${lines.join('\r\n')}\r\n\r\n${encoded}\r\n`;
}

export function replySubject(original: string): string {
  const clean = stripControl(decodeMimeWords(original));
  return /^re:\s*/i.test(clean) ? clean : `Re: ${clean}`;
}

// ---------- new mail with files ----------

export type MimeFile = { name: string; mime: string; data: Buffer };

const CRLF = '\r\n';

function base64Lines(data: Buffer): string {
  const encoded = data.toString('base64');
  const lines: string[] = [];
  for (let i = 0; i < encoded.length; i += 76) lines.push(encoded.slice(i, i + 76));
  return lines.join(CRLF);
}

const boundary = () => `amadeus-${randomBytes(12).toString('hex')}`;
const crlf = (text: string) => text.replace(/\r\n|\r|\n/g, CRLF);

function textPart(subtype: 'plain' | 'html', text: string): string {
  return (
    `Content-Type: text/${subtype}; charset="UTF-8"${CRLF}Content-Transfer-Encoding: base64${CRLF}${CRLF}` +
    base64Lines(Buffer.from(crlf(text), 'utf8'))
  );
}

// A part is "headers, blank line, body"; a multipart is itself such a part, so they nest.
function multipart(subtype: 'mixed' | 'related' | 'alternative', parts: string[]): string {
  const mark = boundary();
  return (
    `Content-Type: multipart/${subtype}; boundary="${mark}"${CRLF}${CRLF}` +
    parts.map((part) => `--${mark}${CRLF}${part}${CRLF}`).join('') +
    `--${mark}--`
  );
}

const HTML_ESCAPES: Record<string, string> = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' };
export const htmlEscape = (text: string) => text.replace(/[&<>"']/g, (c) => HTML_ESCAPES[c]);

function bodyHtml(text: string, images: { cid: string; name: string }[]): string {
  const lines = text.split(/\r\n|\r|\n/).map(htmlEscape).join('<br>');
  const pictures = images
    .map((i) => `<p><img src="cid:${i.cid}" alt="${htmlEscape(i.name)}" style="max-width:100%;height:auto"></p>`)
    .join('');
  return (
    '<!DOCTYPE html><html><head><meta charset="utf-8"></head><body>' +
    `<div style="white-space:pre-wrap">${lines}</div>${pictures}</body></html>`
  );
}

const PLAIN_NAME = /^[\x20-\x7e]*$/;
const NEEDS_QUOTING = /["\\]/;
const ATTRIBUTE_CHAR = /[A-Za-z0-9!#$&+\-.^_`|~]/;

// Content-Disposition file name: a plain quoted string when that is exact, otherwise RFC 2231 `filename*`
// (UTF-8, percent-encoded, split into continuations so no header line grows long) plus an ASCII fallback.
function fileNameParam(name: string): string {
  if (PLAIN_NAME.test(name) && !NEEDS_QUOTING.test(name)) return `filename="${name}"`;
  // Only old readers use the fallback, so it is kept short (extension intact) to keep the header line short too.
  const ascii = name
    .normalize('NFD')
    .replace(/[\u0300-\u036f]/g, '')
    .replace(/ı/g, 'i')
    .replace(/[^\x20-\x7e]|["\\]/g, '_');
  const dot = ascii.lastIndexOf('.');
  const fallback = ascii.length <= 56 ? ascii : `${ascii.slice(0, 40)}${dot > 0 && ascii.length - dot <= 12 ? ascii.slice(dot) : ''}`;
  const pieces = [...name].map((ch) =>
    [...Buffer.from(ch, 'utf8')]
      .map((b) => (ATTRIBUTE_CHAR.test(String.fromCharCode(b)) ? String.fromCharCode(b) : `%${b.toString(16).toUpperCase().padStart(2, '0')}`))
      .join(''),
  );
  const segments: string[] = [];
  let current = '';
  for (const piece of pieces) {
    if (current.length + piece.length > 48) {
      segments.push(current);
      current = '';
    }
    current += piece;
  }
  segments.push(current);
  const encoded =
    segments.length === 1
      ? [`filename*=UTF-8''${segments[0]}`]
      : segments.map((s, i) => (i === 0 ? `filename*0*=UTF-8''${s}` : `filename*${i}*=${s}`));
  return [...encoded, `filename="${fallback}"`].join(`;${CRLF} `);
}

// Content-Type name (the older spelling many readers still use): an RFC 2047 word when plain ASCII will not do.
function contentTypeName(name: string): string {
  return PLAIN_NAME.test(name) && !NEEDS_QUOTING.test(name) ? `"${name}"` : `"${encodeWords(name, 36)}"`; // shorter words: the first one shares its line with `name=`
}

function filePart(file: MimeFile, disposition: 'attachment' | 'inline', cid?: string): string {
  return [
    `Content-Type: ${file.mime};${CRLF} name=${contentTypeName(file.name)}`,
    `Content-Disposition: ${disposition};${CRLF} ${fileNameParam(file.name)}`,
    ...(cid ? [`Content-ID: <${cid}>`] : []),
    'Content-Transfer-Encoding: base64',
    '',
    base64Lines(file.data),
  ].join(CRLF);
}

// A new mail from nothing. No files: plain text, like a reply. Pictures: multipart/related holding the text/plain
// and text/html alternatives and the pictures by Content-ID. Attachments: everything wrapped in multipart/mixed.
export function buildNewMime(input: {
  to: string;
  subject: string;
  body: string;
  attachments: MimeFile[];
  inline: MimeFile[];
}): Buffer {
  const plain = textPart('plain', input.body);
  let content = plain;
  if (input.inline.length > 0) {
    const images = input.inline.map((file) => ({ file, cid: `${randomBytes(12).toString('hex')}@amadeus.local` }));
    const alternative = multipart('alternative', [
      plain,
      textPart('html', bodyHtml(input.body, images.map((i) => ({ cid: i.cid, name: i.file.name })))),
    ]);
    content = multipart('related', [alternative, ...images.map((i) => filePart(i.file, 'inline', i.cid))]);
  }
  if (input.attachments.length > 0) {
    content = multipart('mixed', [content, ...input.attachments.map((file) => filePart(file, 'attachment'))]);
  }
  const head = [`To: ${input.to}`, `Subject: ${encodeHeaderValue(input.subject)}`, 'MIME-Version: 1.0'].join(CRLF);
  return Buffer.from(`${head}${CRLF}${content}${CRLF}`, 'utf8');
}
