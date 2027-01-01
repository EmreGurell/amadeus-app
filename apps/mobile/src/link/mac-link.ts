// A phone's pairing with the owner's computer, and the QR link that starts it.
export interface MacLink {
  serverUrl: string; // the server that relays; the pairing is good for no other
  hostId: string;
  keyId: string;
  key: string; // 32 bytes, base64url
  token: string; // this phone's device token on the computer
  deviceId: string;
  name: string;
}

export interface MacInvite {
  serverUrl: string;
  hostId: string;
  keyId: string;
  key: string;
  name: string;
}

const HOST = /^[0-9a-f]{8,64}$/;
const KEY_ID = /^[A-Za-z0-9]{1,64}$/;
const KEY = /^[A-Za-z0-9_-]{43}$/;

// The parameters of amadeus://mac?..., or null when they are not one of ours.
export function parseMacInvite(params: Record<string, string | string[] | undefined>): MacInvite | null {
  const one = (name: string) => (typeof params[name] === 'string' ? params[name] as string : '');
  const invite = { serverUrl: one('s').replace(/\/+$/, ''), hostId: one('h'), keyId: one('i'), key: one('k'), name: one('n').slice(0, 60) || 'Bilgisayar' };
  return one('v') === '1' && HOST.test(invite.hostId) && KEY_ID.test(invite.keyId) && KEY.test(invite.key) && invite.serverUrl
    ? invite : null;
}

export function parseMacLink(value: unknown): MacLink | null {
  const row = value as Partial<MacLink> | null;
  return row && typeof row === 'object'
    && typeof row.serverUrl === 'string' && row.serverUrl !== ''
    && typeof row.hostId === 'string' && HOST.test(row.hostId)
    && typeof row.keyId === 'string' && KEY_ID.test(row.keyId)
    && typeof row.key === 'string' && KEY.test(row.key)
    && typeof row.token === 'string' && row.token.startsWith('amd_')
    && typeof row.deviceId === 'string' && row.deviceId !== ''
    ? { serverUrl: row.serverUrl, hostId: row.hostId, keyId: row.keyId, key: row.key, token: row.token, deviceId: row.deviceId, name: typeof row.name === 'string' && row.name ? row.name : 'Bilgisayar' }
    : null;
}

// What the computer answers to POST /link/pair.
export function macLinkFromAnswer(invite: Pick<MacInvite, 'serverUrl' | 'hostId'>, answer: unknown): MacLink | null {
  const row = answer as Record<string, unknown> | null;
  return parseMacLink(row && { serverUrl: invite.serverUrl, hostId: invite.hostId, keyId: row.key_id, key: row.key, token: row.token, deviceId: row.device_id, name: row.name });
}

const plainUrl = (url: string) => url.trim().replace(/\/+$/, '').toLowerCase();
export const sameServer = (left: string, right: string): boolean => plainUrl(left) === plainUrl(right);

const ALPHABET = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_';
export function fromBase64Url(text: string): Uint8Array {
  const out = new Uint8Array(Math.floor((text.length * 3) / 4));
  let bits = 0; let held = 0; let at = 0;
  for (const char of text) {
    const value = ALPHABET.indexOf(char);
    if (value < 0) throw new Error('bad base64url');
    held = (held << 6) | value; bits += 6;
    if (bits >= 8) { bits -= 8; out[at++] = (held >> bits) & 0xff; held &= (1 << bits) - 1; }
  }
  return out;
}

const STANDARD = `${ALPHABET.slice(0, 62)}+/`;
export function toBase64(bytes: Uint8Array): string {
  let out = '';
  for (let i = 0; i < bytes.length; i += 3) {
    const a = bytes[i]!; const b = bytes[i + 1]; const c = bytes[i + 2];
    out += STANDARD[a >> 2]! + STANDARD[((a & 3) << 4) | ((b ?? 0) >> 4)]!
      + (b === undefined ? '=' : STANDARD[((b & 15) << 2) | ((c ?? 0) >> 6)]!) + (c === undefined ? '=' : STANDARD[c & 63]!);
  }
  return out;
}
