import { decodeMimeWords } from '../src/gmail/mcp/mime';

// A small strict MIME reader for tests: it checks the wire rules while it parses (CRLF only, base64 lines of at
// most 76 characters) so a builder bug cannot hide behind a lenient parser.

export type ParsedPart = {
  headers: Record<string, string>;
  type: string;
  params: Record<string, string>;
  // Decoded file name: RFC 2231 `filename*` first, else the plain/RFC 2047 `filename`.
  filename?: string;
  // Content-Type `name`, RFC 2047 decoded.
  typeName?: string;
  disposition?: string;
  contentId?: string;
  children: ParsedPart[];
  // Decoded body of a leaf part.
  data: Buffer;
};

function splitHeaderBlock(text: string): { head: string; body: string } {
  const end = text.indexOf('\r\n\r\n');
  if (end < 0) throw new Error('no blank line after headers');
  return { head: text.slice(0, end), body: text.slice(end + 4) };
}

function parseHeaders(head: string): Record<string, string> {
  const headers: Record<string, string> = {};
  for (const line of head.replace(/\r\n[ \t]+/g, ' ').split('\r\n')) {
    const colon = line.indexOf(':');
    if (colon <= 0) throw new Error(`bad header line: ${line}`);
    const name = line.slice(0, colon).toLowerCase();
    if (name in headers) throw new Error(`duplicate header ${name}`);
    headers[name] = line.slice(colon + 1).trim();
  }
  return headers;
}

// "type; a=b; c=\"d; e\"" -> { type, params } with raw (still RFC 2231 encoded) parameter names.
function parseValue(value: string): { main: string; raw: [string, string][] } {
  const pieces: string[] = [];
  let current = '';
  let quoted = false;
  for (const ch of value) {
    if (ch === '"') quoted = !quoted;
    if (ch === ';' && !quoted) {
      pieces.push(current);
      current = '';
    } else current += ch;
  }
  pieces.push(current);
  const raw: [string, string][] = pieces.slice(1).map((piece) => {
    const eq = piece.indexOf('=');
    let v = piece.slice(eq + 1).trim();
    if (v.startsWith('"')) v = v.slice(1, -1);
    return [piece.slice(0, eq).trim().toLowerCase(), v];
  });
  return { main: pieces[0].trim().toLowerCase(), raw };
}

function percentDecode(text: string, charset: string): string {
  const bytes: number[] = [];
  for (let i = 0; i < text.length; i++) {
    if (text[i] === '%') {
      bytes.push(parseInt(text.slice(i + 1, i + 3), 16));
      i += 2;
    } else bytes.push(text.charCodeAt(i));
  }
  return new TextDecoder(charset).decode(Uint8Array.from(bytes));
}

// Joins `name*0*`, `name*1*` ... and decodes `name*=charset''value`.
function collectParams(raw: [string, string][]): Record<string, string> {
  const out: Record<string, string> = {};
  const continuations = new Map<string, { index: number; encoded: boolean; value: string }[]>();
  for (const [key, value] of raw) {
    const match = /^([^*]+)\*(?:(\d+)(\*)?)?$/.exec(key);
    if (!match) {
      out[key] = value;
    } else {
      const list = continuations.get(match[1]) ?? [];
      list.push({ index: Number(match[2] ?? 0), encoded: key.endsWith('*'), value });
      continuations.set(match[1], list);
    }
  }
  for (const [name, list] of continuations) {
    list.sort((a, b) => a.index - b.index);
    list.forEach((item, i) => {
      if (item.index !== i) throw new Error(`missing continuation ${i} of ${name}`);
    });
    let charset = 'utf-8';
    let text = '';
    list.forEach((item, i) => {
      let value = item.value;
      if (i === 0 && item.encoded) {
        const m = /^([^']*)'[^']*'(.*)$/.exec(value);
        if (!m) throw new Error('bad RFC 2231 initial segment');
        charset = m[1] || 'utf-8';
        value = m[2];
      }
      text += item.encoded ? percentDecode(value, charset) : value;
    });
    out[`${name}*`] = text;
  }
  return out;
}

export function parseMime(message: Buffer): ParsedPart {
  const text = message.toString('latin1');
  if (/(?<!\r)\n|\r(?!\n)/.test(text)) throw new Error('bare CR or LF in message');
  return parsePart(text);
}

function parsePart(text: string): ParsedPart {
  const { head, body } = splitHeaderBlock(text);
  const headers = parseHeaders(head);
  const { main, raw } = parseValue(headers['content-type'] ?? 'text/plain');
  const params = collectParams(raw);
  const part: ParsedPart = { headers, type: main, params, children: [], data: Buffer.alloc(0) };
  const disposition = parseValue(headers['content-disposition'] ?? '');
  part.disposition = headers['content-disposition'] ? disposition.main : undefined;
  const dispositionParams = collectParams(disposition.raw);
  const plainName = dispositionParams['filename'];
  part.filename = dispositionParams['filename*'] ?? (plainName === undefined ? undefined : decodeMimeWords(plainName));
  part.typeName = params['name*'] ?? (params['name'] === undefined ? undefined : decodeMimeWords(params['name']));
  part.contentId = headers['content-id'];

  if (main.startsWith('multipart/')) {
    const mark = params['boundary'];
    if (!mark) throw new Error('multipart without boundary');
    const chunks = `\r\n${body}`.split(`\r\n--${mark}`);
    if (!chunks[chunks.length - 1].startsWith('--')) throw new Error('multipart not closed');
    // The top-level message ends with one CRLF after the closing delimiter; nested parts end right at it.
    if (!['--', '--\r\n'].includes(chunks[chunks.length - 1])) throw new Error('data after the closing boundary');
    for (const chunk of chunks.slice(1, -1)) {
      if (!chunk.startsWith('\r\n')) throw new Error('boundary line not ended by CRLF');
      part.children.push(parsePart(chunk.slice(2)));
    }
    return part;
  }
  const encoding = (headers['content-transfer-encoding'] ?? '7bit').toLowerCase();
  if (encoding !== 'base64') throw new Error(`unexpected transfer encoding ${encoding}`);
  // A top-level message ends with one CRLF; a part inside a multipart never does (the delimiter takes it).
  const lines = (body.endsWith('\r\n') ? body.slice(0, -2) : body).split('\r\n');
  for (const line of lines) {
    if (line.length > 76 || line.length === 0) throw new Error(`bad base64 line length ${line.length}`);
    if (!/^[A-Za-z0-9+/]+={0,2}$/.test(line)) throw new Error('bad base64 line');
  }
  part.data = Buffer.from(lines.join(''), 'base64');
  return part;
}

// Every leaf part below `part`, depth first.
export function leaves(part: ParsedPart): ParsedPart[] {
  return part.children.length === 0 ? [part] : part.children.flatMap(leaves);
}
