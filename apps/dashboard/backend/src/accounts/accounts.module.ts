import { Module } from '@nestjs/common';
import { DevicesModule } from '../devices/devices.module';
import { AccountsController } from './accounts.controller';
import { AccountsService } from './accounts.service';

@Module({
  imports: [DevicesModule],
  controllers: [AccountsController],
  providers: [AccountsService],
})
export class AccountsModule {}
