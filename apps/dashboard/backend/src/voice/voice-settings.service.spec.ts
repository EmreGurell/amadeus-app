import { createDb, type DrizzleDb } from '../db/client';
import { EventsService } from '../events/events.service';
import { VoiceSettingsService } from './voice-settings.service';

describe('VoiceSettingsService', () => {
  let db: DrizzleDb;
  let service: VoiceSettingsService;

  beforeEach(() => {
    db = createDb(':memory:');
    service = new VoiceSettingsService(db, new EventsService(db));
  });

  it('starts from the Turkish default and keeps one agent override for every device', () => {
    expect(service.get().general.language).toBe('tr-TR');
    const saved = service.save({
      general: { language: 'tr-TR', voiceId: 'yelda', rate: 0.5 },
      agents: { hera: { language: 'en-US', voiceId: 'samantha', rate: 0.4 } },
    });
    expect(saved.agents.hera.voiceId).toBe('samantha');
    expect(service.get()).toEqual(saved);
  });
});
