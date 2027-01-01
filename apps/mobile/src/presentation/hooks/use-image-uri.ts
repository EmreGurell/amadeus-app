import { useEffect, useState } from 'react';
import { appFetch, isMacUrl } from '../../data/app-fetch.ts';
import { toBase64 } from '../../link/mac-link.ts';

// The system's image loader cannot go through the link, so a picture on the computer is read by the app itself.
// Its address changes with its content: one read per address is enough. The key names this phone's pairing too: every
// computer has the same address here, and another one's picture must not be shown.
const pictures = new Map<string, Promise<string>>();
const MAX_KEPT = 100;

const keyOf = (uri: string, headers: Record<string, string>) => `${headers.Authorization ?? ''} ${uri}`;

function read(uri: string, headers: Record<string, string>): Promise<string> {
  const key = keyOf(uri, headers);
  const known = pictures.get(key);
  if (known) return known;
  const loading = appFetch(uri, { headers }).then(async (response) => {
    if (!response.ok) throw new Error(String(response.status));
    const type = response.headers.get('content-type') ?? 'image/png';
    return `data:${type};base64,${toBase64(new Uint8Array(await response.arrayBuffer()))}`;
  });
  if (pictures.size >= MAX_KEPT) pictures.delete(pictures.keys().next().value!);
  pictures.set(key, loading);
  loading.catch(() => { if (pictures.get(key) === loading) pictures.delete(key); });
  return loading;
}

// What an <Image> can show for `uri`: itself, or the picture's own bytes; null while (or when) they cannot be read.
export function useImageUri(uri: string | null, headers: Record<string, string>): string | null {
  const far = uri !== null && isMacUrl(uri);
  const key = far ? keyOf(uri, headers) : null;
  const [loaded, setLoaded] = useState<{ key: string; data: string } | null>(null);
  useEffect(() => {
    if (key === null) return undefined;
    let live = true;
    read(uri!, headers).then((data) => { if (live) setLoaded({ key, data }); }, () => {});
    return () => { live = false; };
  }, [key]);
  return far ? (loaded?.key === key ? loaded!.data : null) : uri;
}
