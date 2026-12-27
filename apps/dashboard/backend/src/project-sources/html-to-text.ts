interface HtmlTag {
  name: string;
  closing: boolean;
  selfClosing: boolean;
}

interface HtmlToken {
  tag?: HtmlTag;
  text?: string;
}

const RAW_OMIT_TAGS = new Set([
  'script',
  'style',
  'noscript',
  'svg',
  'template',
  'iframe',
]);
const UTILITY_OMIT_TAGS = new Set(['nav', 'footer', 'aside', 'form']);
const BLOCK_TAGS = new Set([
  'address',
  'article',
  'blockquote',
  'body',
  'br',
  'dd',
  'div',
  'dl',
  'dt',
  'fieldset',
  'figcaption',
  'figure',
  'h1',
  'h2',
  'h3',
  'h4',
  'h5',
  'h6',
  'header',
  'hr',
  'li',
  'main',
  'ol',
  'p',
  'pre',
  'section',
  'table',
  'td',
  'th',
  'tr',
  'ul',
]);

const NAMED_ENTITIES: Readonly<Record<string, string>> = {
  amp: '&',
  apos: "'",
  nbsp: ' ',
  lt: '<',
  gt: '>',
  quot: '"',
  copy: '©',
  reg: '®',
  trade: '™',
  hellip: '…',
  mdash: '—',
  ndash: '–',
  lsquo: '‘',
  rsquo: '’',
  ldquo: '“',
  rdquo: '”',
  bull: '•',
  middot: '·',
  euro: '€',
  pound: '£',
  yen: '¥',
  cent: '¢',
  sect: '§',
  para: '¶',
  deg: '°',
  plusmn: '±',
  times: '×',
  divide: '÷',
  laquo: '«',
  raquo: '»',
  iexcl: '¡',
  iquest: '¿',
  frac12: '½',
  frac14: '¼',
  frac34: '¾',
  auml: 'ä',
  Auml: 'Ä',
  aring: 'å',
  Aring: 'Å',
  euml: 'ë',
  Euml: 'Ë',
  eacute: 'é',
  Eacute: 'É',
  aacute: 'á',
  Aacute: 'Á',
  iacute: 'í',
  Iacute: 'Í',
  oacute: 'ó',
  Oacute: 'Ó',
  uacute: 'ú',
  Uacute: 'Ú',
  agrave: 'à',
  Agrave: 'À',
  egrave: 'è',
  Egrave: 'È',
  iuml: 'ï',
  Iuml: 'Ï',
  ouml: 'ö',
  Ouml: 'Ö',
  uuml: 'ü',
  Uuml: 'Ü',
  ntilde: 'ñ',
  Ntilde: 'Ñ',
  ccedil: 'ç',
  Ccedil: 'Ç',
  eth: 'ð',
  ETH: 'Ð',
  thorn: 'þ',
  THORN: 'Þ',
  szlig: 'ß',
};

export function htmlToText(html: string): { title: string; text: string } {
  let hasPrimaryRegion = false;
  scanHtml(html, ({ tag }) => {
    if (tag && !tag.closing && (tag.name === 'main' || tag.name === 'article')) {
      hasPrimaryRegion = true;
    }
  });

  const titleParts: string[] = [];
  const firstHeadingParts: string[] = [];
  let titleDepth = 0;
  let headingDepth = 0;
  let titleFound = false;
  let firstHeadingFound = false;
  const output: string[] = [];
  let primaryDepth = 0;
  let utilityDepth = 0;

  scanHtml(html, (token) => {
    const tag = token.tag;
    if (!tag) {
      if (token.text === undefined) return;
      const decoded = decodeEntities(token.text);
      if (titleDepth > 0) titleParts.push(decoded);
      if (headingDepth > 0) firstHeadingParts.push(decoded);
      if (
        (hasPrimaryRegion ? primaryDepth > 0 : true) &&
        utilityDepth === 0
      ) {
        output.push(decoded);
      }
      return;
    }

    if (tag.name === 'title') {
      if (tag.closing) titleDepth = Math.max(0, titleDepth - 1);
      else if (titleDepth === 0 && !titleFound) {
        titleFound = true;
        titleDepth = 1;
      }
    }
    if (/^h[1-6]$/u.test(tag.name)) {
      if (tag.closing) headingDepth = Math.max(0, headingDepth - 1);
      else if (!firstHeadingFound && headingDepth === 0) {
        firstHeadingFound = true;
        headingDepth = 1;
      }
    }

    if (tag.name === 'main' || tag.name === 'article') {
      if (tag.closing) primaryDepth = Math.max(0, primaryDepth - 1);
      else if (!tag.selfClosing) primaryDepth += 1;
    }
    if (UTILITY_OMIT_TAGS.has(tag.name)) {
      if (tag.closing) utilityDepth = Math.max(0, utilityDepth - 1);
      else if (!tag.selfClosing) utilityDepth += 1;
    }

    const visible = (hasPrimaryRegion ? primaryDepth > 0 || tag.closing : true) && utilityDepth === 0;
    if (!visible) return;
    if (!tag.closing && /^h[1-6]$/u.test(tag.name)) {
      appendLineBreak(output);
      output.push('#'.repeat(Number(tag.name[1])), ' ');
    } else if (!tag.closing && tag.name === 'li') {
      appendLineBreak(output);
      output.push('- ');
    } else if (BLOCK_TAGS.has(tag.name)) {
      appendLineBreak(output);
    }
  });

  const normalizedTitle = normalizeText(titleParts.join(''));
  const fallbackHeading = normalizeText(firstHeadingParts.join(''));
  return {
    title: normalizedTitle || fallbackHeading,
    text: normalizeText(output.join('')),
  };
}

function scanHtml(html: string, visit: (token: HtmlToken) => void): void {
  let cursor = 0;
  let rawTag = '';
  while (cursor < html.length) {
    if (rawTag !== '') {
      const closing = findClosingRawTag(html, cursor, rawTag);
      if (closing === -1) return;
      cursor = closing;
      rawTag = '';
    }

    const opening = html.indexOf('<', cursor);
    if (opening === -1) {
      visit({ text: html.slice(cursor) });
      return;
    }
    if (opening > cursor) visit({ text: html.slice(cursor, opening) });
    if (html.startsWith('<!--', opening)) {
      const commentEnd = html.indexOf('-->', opening + 4);
      cursor = commentEnd === -1 ? html.length : commentEnd + 3;
      continue;
    }

    const parsed = parseTag(html, opening);
    if (!parsed) {
      visit({ text: '<' });
      cursor = opening + 1;
      continue;
    }
    cursor = parsed.end;
    visit({ tag: parsed.tag });
    if (
      !parsed.tag.closing &&
      !parsed.tag.selfClosing &&
      RAW_OMIT_TAGS.has(parsed.tag.name)
    ) {
      rawTag = parsed.tag.name;
    }
  }
}

function parseTag(
  html: string,
  opening: number,
): { end: number; tag: HtmlTag } | null {
  let cursor = opening + 1;
  let closing = false;
  if (html[cursor] === '/') {
    closing = true;
    cursor += 1;
  }
  while (isHtmlSpace(html[cursor])) cursor += 1;
  const nameStart = cursor;
  while (isTagNameCharacter(html[cursor])) cursor += 1;
  if (cursor === nameStart) return null;
  const name = html.slice(nameStart, cursor).toLowerCase();

  let quote = '';
  while (cursor < html.length) {
    const character = html[cursor];
    if (quote !== '') {
      if (character === quote) quote = '';
    } else if (character === '"' || character === "'") {
      quote = character;
    } else if (character === '>') {
      let previous = cursor - 1;
      while (previous > nameStart && isHtmlSpace(html[previous])) previous -= 1;
      return {
        end: cursor + 1,
        tag: {
          name,
          closing,
          selfClosing: html[previous] === '/',
        },
      };
    }
    cursor += 1;
  }
  return null;
}

function findClosingRawTag(html: string, from: number, name: string): number {
  let cursor = from;
  while (cursor < html.length) {
    const candidate = html.indexOf('<', cursor);
    if (candidate === -1) return -1;
    if (
      html[candidate + 1] === '/' &&
      matchesAsciiIgnoreCase(html, candidate + 2, name)
    ) {
      const boundary = html[candidate + 2 + name.length];
      if (boundary === '>' || isHtmlSpace(boundary) || boundary === '/') {
        const parsed = parseTag(html, candidate);
        if (parsed?.tag.closing) return candidate;
      }
    }
    cursor = candidate + 1;
  }
  return -1;
}

function decodeEntities(value: string): string {
  const output: string[] = [];
  let cursor = 0;
  while (cursor < value.length) {
    if (value[cursor] !== '&') {
      output.push(value[cursor]);
      cursor += 1;
      continue;
    }
    const semicolonOffset = value.slice(cursor + 1, cursor + 33).indexOf(';');
    if (semicolonOffset === -1) {
      output.push('&');
      cursor += 1;
      continue;
    }
    const semicolon = cursor + 1 + semicolonOffset;
    const name = value.slice(cursor + 1, semicolon);
    const decoded = decodeEntity(name);
    if (decoded === null) {
      output.push('&');
      cursor += 1;
      continue;
    }
    output.push(decoded);
    cursor = semicolon + 1;
  }
  return output.join('');
}

function decodeEntity(name: string): string | null {
  if (name.startsWith('#')) {
    const hex = name[1] === 'x' || name[1] === 'X';
    const digits = name.slice(hex ? 2 : 1);
    if (digits.length === 0) return null;
    let value = 0;
    for (const digit of digits) {
      const code = digit.charCodeAt(0);
      const parsed = hex
        ? code >= 48 && code <= 57
          ? code - 48
          : code >= 65 && code <= 70
            ? code - 55
            : code >= 97 && code <= 102
              ? code - 87
              : -1
        : code >= 48 && code <= 57
          ? code - 48
          : -1;
      if (parsed < 0) return null;
      value = value * (hex ? 16 : 10) + parsed;
      if (value > 0x10ffff) return '\uFFFD';
    }
    if (value === 0 || (value >= 0xd800 && value <= 0xdfff)) return '\uFFFD';
    return String.fromCodePoint(value);
  }
  return NAMED_ENTITIES[name] ?? null;
}

function normalizeText(value: string): string {
  const output: string[] = [];
  let pendingSpace = false;
  let newlines = 0;
  for (let index = 0; index < value.length; index += 1) {
    const character = value[index];
    if (character === '\r') {
      if (value[index + 1] === '\n') index += 1;
      pendingSpace = false;
      newlines += 1;
      continue;
    }
    if (character === '\n') {
      pendingSpace = false;
      newlines += 1;
      continue;
    }
    if (character === ' ' || character === '\t' || character === '\f') {
      pendingSpace = true;
      continue;
    }
    if (newlines > 0) {
      output.push('\n'.repeat(Math.min(newlines, 2)));
      newlines = 0;
      pendingSpace = false;
    } else if (pendingSpace && output.length > 0 && output[output.length - 1] !== '\n') {
      output.push(' ');
      pendingSpace = false;
    }
    output.push(character);
  }
  return output.join('').trim();
}

function appendLineBreak(output: string[]): void {
  if (output.length === 0 || output[output.length - 1] === '\n') return;
  output.push('\n');
}

function matchesAsciiIgnoreCase(value: string, start: number, expected: string): boolean {
  if (start + expected.length > value.length) return false;
  for (let index = 0; index < expected.length; index += 1) {
    const actual = value.charCodeAt(start + index);
    const lower = actual >= 65 && actual <= 90 ? actual + 32 : actual;
    if (lower !== expected.charCodeAt(index)) return false;
  }
  return true;
}

function isHtmlSpace(value: string | undefined): boolean {
  return value === ' ' || value === '\n' || value === '\r' || value === '\t' || value === '\f';
}

function isTagNameCharacter(value: string | undefined): boolean {
  if (value === undefined) return false;
  const code = value.charCodeAt(0);
  return (
    (code >= 65 && code <= 90) ||
    (code >= 97 && code <= 122) ||
    (code >= 48 && code <= 57) ||
    value === '-' ||
    value === ':'
  );
}
