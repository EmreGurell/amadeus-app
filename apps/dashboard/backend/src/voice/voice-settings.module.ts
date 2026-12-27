import { Module } from '@nestjs/common';
import { VoiceSettingsController } from './voice-settings.controller';
import { VoiceSettingsService } from './voice-settings.service';

@Module({
  controllers: [VoiceSettingsController],
  providers: [VoiceSettingsService],
})
export class VoiceSettingsModule {}
