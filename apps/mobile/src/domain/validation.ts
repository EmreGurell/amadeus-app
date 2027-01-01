// Domain rule shared by pairing (device-enrollment.ts, pre-Clean-Architecture)
// and stored-config restore (secure-config.ts): both duplicated this exact
// check before the split into layers, which is the kind of drift Clean
// Architecture's single-source-of-truth-per-rule is meant to prevent.
export function assertSecureServerUrl(baseUrl: string): string {
  const trimmed = baseUrl.trim().replace(/\/$/, '');
  let parsed: URL;
  try { parsed = new URL(trimmed); } catch { throw new Error(trimmed ? 'Sunucu adresi geçersiz, https:// ile başlamalı' : 'Sunucu adresini yaz'); }
  // 10.0.2.2 is the Android emulator's alias for the host machine's loopback.
  const local = ['localhost', '127.0.0.1', '10.0.2.2'].includes(parsed.hostname);
  if (parsed.protocol !== 'https:' && !(local && parsed.protocol === 'http:')) {
    throw new Error('Sunucu adresi HTTPS olmalı');
  }
  return trimmed;
}
