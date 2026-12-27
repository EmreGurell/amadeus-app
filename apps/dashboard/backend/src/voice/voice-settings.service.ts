import { Inject, Injectable } from '@nestjs/common';
import { eq } from 'drizzle-orm';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { voiceSettings } from '../db/schema';
import { EventsService } from '../events/events.service';
import {
  defaultVoiceSettingsDocument,
  normalizeVoiceSettings,
  type VoiceSettingsDocument,
} from './voice-settings.document';

const VOICE_SETTINGS_ID = 'default';

@Injectable()
export class VoiceSettingsService {
  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    private readonly events: EventsService,
  ) {}

  get(): VoiceSettingsDocument {
    const row = this.db.select().from(voiceSettings).where(eq(voiceSettings.id, VOICE_SETTINGS_ID)).get();
    if (!row) return defaultVoiceSettingsDocument();
    try {
      return normalizeVoiceSettings(JSON.parse(row.document));
    } catch {
      return defaultVoiceSettingsDocument();
    }
  }

  save(input: unknown): VoiceSettingsDocument {
    const document = normalizeVoiceSettings(input);
    const now = new Date();
    const json = JSON.stringify(document);
    this.db
      .insert(voiceSettings)
      .values({ id: VOICE_SETTINGS_ID, document: json, updated_at: now })
      .onConflictDoUpdate({
        target: voiceSettings.id,
        set: { document: json, updated_at: now },
      })
      .run();
    this.events.record('voice_settings', VOICE_SETTINGS_ID, 'updated', now);
    return document;
  }
}
