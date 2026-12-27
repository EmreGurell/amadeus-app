import { Injectable, Logger, ServiceUnavailableException } from '@nestjs/common';
import { TokenStoreService } from './token-store.service';

const DEVICE_CODE_URL = 'https://github.com/login/device/code';
const ACCESS_TOKEN_URL = 'https://github.com/login/oauth/access_token';
const SCOPE = 'repo';

// Shared with "Sign in with GitHub" (auth/github-sign-in.service.ts).
// The OAuth app belongs to whoever runs this server: its id and secret come
// from the environment, and without an id GitHub sign-in is off.
export function githubConfigured(): boolean {
  return Boolean(process.env.GITHUB_OAUTH_CLIENT_ID?.trim());
}

export function githubClientId(): string {
  const id = process.env.GITHUB_OAUTH_CLIENT_ID?.trim();
  if (!id) {
    throw new ServiceUnavailableException(
      'GitHub girişi bu sunucuda ayarlı değil',
    );
  }
  return id;
}

interface DeviceCodeState {
  deviceCode: string;
  intervalSec: number;
  expiresAt: number;
  nextPollAllowedAt: number;
}

export type DeviceFlowStatus =
  | { status: 'not_started' }
  | { status: 'pending' }
  | { status: 'complete' }
  | { status: 'expired' }
  | { status: 'error'; message: string };

@Injectable()
export class GithubAuthService {
  private readonly logger = new Logger(GithubAuthService.name);
  private state: DeviceCodeState | null = null;

  constructor(private readonly tokenStore: TokenStoreService) {}

  private clientId(): string {
    return githubClientId();
  }

  private clientSecret(): string {
    const secret = process.env.GITHUB_OAUTH_CLIENT_SECRET;
    if (!secret) {
      throw new Error(
        'GITHUB_OAUTH_CLIENT_SECRET is not set - export it before starting the backend (see .secrets/github-oauth-client-secret.txt)',
      );
    }
    return secret;
  }

  async startDeviceFlow(): Promise<{ userCode: string; verificationUri: string; expiresIn: number; intervalSec: number }> {
    const res = await fetch(DEVICE_CODE_URL, {
      method: 'POST',
      headers: { Accept: 'application/json', 'Content-Type': 'application/x-www-form-urlencoded' },
      body: new URLSearchParams({ client_id: this.clientId(), scope: SCOPE }),
    });
    if (!res.ok) {
      throw new Error(`GitHub device code request failed: ${res.status}`);
    }
    const body = (await res.json()) as {
      device_code: string;
      user_code: string;
      verification_uri: string;
      expires_in: number;
      interval: number;
    };

    this.state = {
      deviceCode: body.device_code,
      intervalSec: body.interval,
      expiresAt: Date.now() + body.expires_in * 1000,
      nextPollAllowedAt: 0,
    };

    return {
      userCode: body.user_code,
      verificationUri: body.verification_uri,
      expiresIn: body.expires_in,
      intervalSec: body.interval,
    };
  }

  // Never returns the token itself - the frontend only needs to know when
  // to stop polling and move to the repo picker.
  async pollStatus(): Promise<DeviceFlowStatus> {
    if (!this.state) return { status: 'not_started' };
    if (Date.now() > this.state.expiresAt) {
      this.state = null;
      return { status: 'expired' };
    }
    if (Date.now() < this.state.nextPollAllowedAt) {
      return { status: 'pending' };
    }

    this.state.nextPollAllowedAt = Date.now() + this.state.intervalSec * 1000;

    const res = await fetch(ACCESS_TOKEN_URL, {
      method: 'POST',
      headers: { Accept: 'application/json', 'Content-Type': 'application/x-www-form-urlencoded' },
      body: new URLSearchParams({
        client_id: this.clientId(),
        client_secret: this.clientSecret(),
        device_code: this.state.deviceCode,
        grant_type: 'urn:ietf:params:oauth:grant-type:device_code',
      }),
    });
    const body = (await res.json()) as { access_token?: string; token_type?: string; scope?: string; error?: string };

    if (body.access_token) {
      this.tokenStore.save({
        access_token: body.access_token,
        token_type: body.token_type ?? 'bearer',
        scope: body.scope ?? SCOPE,
        created_at: new Date().toISOString(),
      });
      this.state = null;
      return { status: 'complete' };
    }

    switch (body.error) {
      case 'authorization_pending':
        return { status: 'pending' };
      case 'slow_down':
        this.state.nextPollAllowedAt = Date.now() + (this.state.intervalSec + 5) * 1000;
        return { status: 'pending' };
      case 'expired_token':
        this.state = null;
        return { status: 'expired' };
      default:
        this.logger.warn(`Unexpected device flow error: ${body.error}`);
        return { status: 'error', message: body.error ?? 'unknown_error' };
    }
  }

  isConnected(): boolean {
    return this.tokenStore.read() !== null;
  }
}
