import { Body, Controller, Get, Post } from '@nestjs/common';
import { GithubAuthService } from './github-auth.service';
import { ReposService } from './repos.service';
import { VaultConfigService } from './vault-config.service';

@Controller('github')
export class GithubAuthController {
  constructor(
    private readonly auth: GithubAuthService,
    private readonly repos: ReposService,
    private readonly vaultConfig: VaultConfigService,
  ) {}

  @Get('status')
  status() {
    return { connected: this.auth.isConnected() };
  }

  @Get('vault-status')
  vaultStatus() {
    return this.vaultConfig.status();
  }

  @Post('device/start')
  start() {
    return this.auth.startDeviceFlow();
  }

  @Get('device/poll')
  poll() {
    return this.auth.pollStatus();
  }

  @Get('repos')
  listRepos() {
    return this.repos.list();
  }

  @Post('vault-config')
  async selectRepo(@Body('fullName') fullName: string) {
    await this.vaultConfig.selectRepo(fullName);
    return { status: 'saved' };
  }
}
