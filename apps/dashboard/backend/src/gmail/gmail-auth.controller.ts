import { Controller, Get, Post } from '@nestjs/common';
import { GmailAuthService } from './gmail-auth.service';

@Controller('gmail')
export class GmailAuthController {
  constructor(private readonly gmail: GmailAuthService) {}

  @Get('status')
  status(): { client_ready: boolean; connected: boolean; can_act: boolean } {
    return {
      client_ready: this.gmail.clientReady(),
      connected: this.gmail.isConnected(),
      can_act: this.gmail.canAct(),
    };
  }

  @Post('connect')
  connect(): Promise<{ url: string }> {
    return this.gmail.startConnect();
  }

  @Post('disconnect')
  disconnect(): { ok: true } {
    this.gmail.disconnect();
    return { ok: true };
  }
}
