/** One boundary for address entry, remembered URLs and external-open actions. */
export function normalizePreviewUrl(input: string): string | null {
  const value = input.trim();
  if (!value || /[\s\u0000-\u001f\u007f\\]/.test(value) || value.startsWith("//")) return null;
  let candidate = value;
  if (!/^https?:\/\//i.test(value)) {
    // A colon in a host:port is not a URI scheme. Arbitrary schemes stay rejected.
    const hostPort = /^(?:localhost|[\w-]+(?:\.[\w-]+)+|\[::1\]):\d+(?:[/?#]|$)/i.test(value);
    if (/^[a-z][a-z\d+.-]*:/i.test(value) && !hostPort) return null;
    const loopback = /^(?:localhost|127\.0\.0\.1|\[::1\])(?=[:/?#]|$)/i.test(value);
    candidate = `${loopback ? "http" : "https"}://${value}`;
  }
  try {
    const url = new URL(candidate);
    if (!["http:", "https:"].includes(url.protocol) || !url.hostname || url.username || url.password) return null;
    return url.href;
  } catch { return null; }
}
