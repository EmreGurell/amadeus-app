// A link in assistant text is opened only when it is a web or mail address; anything else (javascript:, file:,
// app schemes) is shown but never launched.
const SAFE_SCHEMES = new Set(['http:', 'https:', 'mailto:']);

export function safeLinkUrl(url: string): string | null {
  const text = url.trim();
  const scheme = /^([a-z][a-z0-9+.-]*:)/i.exec(text)?.[1]?.toLowerCase();
  return scheme && SAFE_SCHEMES.has(scheme) ? text : null;
}

// The label shown where an image would be: the phone does not fetch addresses an assistant's text names.
export function imagePlaceholder(alt: string | undefined): string {
  const text = (alt ?? '').trim();
  return text ? `Görsel: ${text}` : 'Görsel';
}
