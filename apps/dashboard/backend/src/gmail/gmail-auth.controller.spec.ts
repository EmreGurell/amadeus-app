import { GmailAuthController } from './gmail-auth.controller';
import type { GmailAuthService } from './gmail-auth.service';

describe('GmailAuthController status', () => {
  it('reports can_act next to connected', () => {
    const service = { clientReady: () => true, isConnected: () => true, canAct: () => false } as unknown as GmailAuthService;
    expect(new GmailAuthController(service).status()).toEqual({ client_ready: true, connected: true, can_act: false });
  });
});
