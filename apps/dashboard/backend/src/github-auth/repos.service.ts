import { Injectable, UnauthorizedException } from '@nestjs/common';
import { TokenStoreService } from './token-store.service';

export interface RepoSummary {
  fullName: string;
  htmlUrl: string;
  private: boolean;
  updatedAt: string;
}

@Injectable()
export class ReposService {
  constructor(private readonly tokenStore: TokenStoreService) {}

  async list(): Promise<RepoSummary[]> {
    const token = this.tokenStore.read();
    if (!token) {
      throw new UnauthorizedException('Not connected to GitHub yet - complete the device flow first');
    }

    const res = await fetch('https://api.github.com/user/repos?per_page=100&sort=updated', {
      headers: {
        Authorization: `Bearer ${token.access_token}`,
        Accept: 'application/vnd.github+json',
      },
    });
    if (res.status === 401) {
      this.tokenStore.clear();
      throw new UnauthorizedException('GitHub authorization expired - connect again');
    }
    if (!res.ok) {
      throw new Error(`GitHub repo list failed: ${res.status}`);
    }

    const repos = (await res.json()) as Array<{
      full_name: string;
      html_url: string;
      private: boolean;
      updated_at: string;
    }>;

    return repos.map((r) => ({
      fullName: r.full_name,
      htmlUrl: r.html_url,
      private: r.private,
      updatedAt: r.updated_at,
    }));
  }
}
