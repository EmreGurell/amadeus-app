import { Injectable, UnauthorizedException } from '@nestjs/common';
import { gatewayAuthHeaders, gatewayUrl } from '../gateway-client';
import { TokenStoreService } from './token-store.service';

export interface VaultStatus {
  configured: boolean;
  repo_url: string;
}

@Injectable()
export class VaultConfigService {
  constructor(private readonly tokenStore: TokenStoreService) {}

  // Thin proxy to GET /v1/config/vault (Amadeus#11) - dashboard's
  // "Entegrasyonlar" panel's vault half, GithubAuthController.status()'un
  // GitHub half'ıyla aynı desen.
  async status(): Promise<VaultStatus> {
    const res = await fetch(`${gatewayUrl()}/v1/config/vault`, { headers: gatewayAuthHeaders() });
    if (!res.ok) {
      throw new Error(`Gateway rejected vault status (${res.status}): ${await res.text()}`);
    }
    return (await res.json()) as VaultStatus;
  }

  async selectRepo(fullName: string): Promise<void> {
    const token = this.tokenStore.read();
    if (!token) {
      throw new UnauthorizedException('Not connected to GitHub yet - complete the device flow first');
    }

    const repoUrl = `https://github.com/${fullName}.git`;

    const res = await fetch(`${gatewayUrl()}/v1/config/vault`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...gatewayAuthHeaders() },
      body: JSON.stringify({ repo_url: repoUrl, oauth_token: token.access_token }),
    });

    if (!res.ok) {
      const body = await res.text();
      throw new Error(`Gateway rejected vault config (${res.status}): ${body}`);
    }
  }
}
