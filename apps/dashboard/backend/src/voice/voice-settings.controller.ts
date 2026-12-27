import { Body, Controller, Get, Put } from '@nestjs/common';
import { VoiceSettingsService } from './voice-settings.service';

@Controller('voice-settings')
export class VoiceSettingsController {
  constructor(private readonly voice: VoiceSettingsService) {}

  @Get()
  get() {
    return this.voice.get();
  }

  @Put()
  put(@Body() body: unknown) {
    return this.voice.save(body);
  }
}
