import { Module } from '@nestjs/common';
import { DevicesModule } from '../devices/devices.module';
import { PhoneLinkController } from './phone-link.controller';
import { PhoneLinkService } from './phone-link.service';

@Module({
  imports: [DevicesModule],
  controllers: [PhoneLinkController],
  providers: [PhoneLinkService],
  exports: [PhoneLinkService],
})
export class PhoneLinkModule {}
