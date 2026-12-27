// S4: server-side OAuth for the browser sign-in page. The client (id and
// secret) belongs to this server and comes from its environment; the browser
// only follows redirects. A provider with a missing piece is off.
export type OAuthProviderId = 'google' | 'github';

export interface OAuthProvider {
  id: OAuthProviderId;
  label: string;
  clientId: string;
  clientSecret: string;
  authorizeUrl: string;
  tokenUrl: string;
  scope: string | null;
}

export interface OAuthSetup {
  // Where the provider sends the browser back: <publicUrl>/auth/callback.
  redirectUri: string | null;
  providers: OAuthProvider[];
  warnings: string[];
}

const KNOWN = {
  google: {
    label: 'Google',
    authorizeUrl: 'https://accounts.google.com/o/oauth2/v2/auth',
    tokenUrl: 'https://oauth2.googleapis.com/token',
    scope: 'openid',
  },
  github: {
    label: 'GitHub',
    authorizeUrl: 'https://github.com/login/oauth/authorize',
    tokenUrl: 'https://github.com/login/oauth/access_token',
    scope: null,
  },
} as const;

const LOOPBACK_NAMES = new Set(['localhost', '127.0.0.1', '[::1]']);

// https, or http on a loopback name (local development); no path, query or
// userinfo, so the redirect URI is exactly what was registered.
export function publicRedirectUri(raw: string | undefined): string | null {
  if (!raw?.trim()) return null;
  let url: URL;
  try {
    url = new URL(raw.trim());
  } catch {
    return null;
  }
  const local = LOOPBACK_NAMES.has(url.hostname);
  if (
    (url.protocol !== 'https:' && !(url.protocol === 'http:' && local)) ||
    url.username ||
    url.password ||
    url.search ||
    url.hash ||
    (url.pathname !== '/' && url.pathname !== '')
  ) {
    return null;
  }
  return `${url.origin}/auth/callback`;
}

export function loadOAuthSetup(env: NodeJS.ProcessEnv): OAuthSetup {
  const warnings: string[] = [];
  const redirectUri = publicRedirectUri(env.AMADEUS_PUBLIC_URL);
  if (env.AMADEUS_PUBLIC_URL?.trim() && !redirectUri) {
    warnings.push(
      'AMADEUS_PUBLIC_URL must be an https origin (http only for localhost) without a path; sign-in providers are off',
    );
  }
  const providers: OAuthProvider[] = [];
  for (const id of Object.keys(KNOWN) as OAuthProviderId[]) {
    const prefix = `AMADEUS_OAUTH_${id.toUpperCase()}`;
    const clientId = env[`${prefix}_CLIENT_ID`]?.trim();
    const clientSecret = env[`${prefix}_CLIENT_SECRET`]?.trim();
    if (!clientId && !clientSecret) continue;
    if (!clientId || !clientSecret) {
      warnings.push(
        `${prefix}_CLIENT_ID and ${prefix}_CLIENT_SECRET must both be set; ${id} sign-in is off`,
      );
      continue;
    }
    if (!redirectUri) {
      warnings.push(
        `${id} sign-in needs AMADEUS_PUBLIC_URL (the server's own https origin); it is off`,
      );
      continue;
    }
    providers.push({ id, clientId, clientSecret, ...KNOWN[id] });
  }
  return { redirectUri, providers: redirectUri ? providers : [], warnings };
}
