import { Module } from '@nestjs/common';
import { DevicesModule } from '../devices/devices.module';
import { ApnsChannel } from './apns-channel';
import { ApnsController } from './apns.controller';
import { ApprovalPushService } from './approval-push.service';
import { PUSH_SENDER, PUSH_TELEGRAM } from './push.types';
import { TelegramChannel } from './telegram-channel';
import { TelegramController } from './telegram.controller';

// Channels (H7.3b-1/2): APNs from the AMADEUS_APNS_* environment (wins; off
// with one warning line when broken) or set up from the UI, and the Telegram
// bot set up from the UI. The poller runs only while at least one of them can deliver.
@Module({
  imports: [DevicesModule],
  controllers: [TelegramController, ApnsController],
  providers: [
    ApnsChannel,
    { provide: PUSH_SENDER, useExisting: ApnsChannel },
    TelegramChannel,
    { provide: PUSH_TELEGRAM, useExisting: TelegramChannel },
    ApprovalPushService,
  ],
  exports: [ApprovalPushService],
})
export class PushModule {}
