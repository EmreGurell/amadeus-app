import { BadRequestException, NotFoundException } from '@nestjs/common';
import { createDb, type DrizzleDb } from '../db/client';
import { agentSkills, agents, projects, skills } from '../db/schema';
import { RuleDraftService } from './rule-draft.service';

describe('RuleDraftService', () => {
  let db: DrizzleDb;
  let service: RuleDraftService;

  beforeEach(() => {
    db = createDb(':memory:');
    service = new RuleDraftService(db);
    const now = new Date();
    db.insert(agents)
      .values({
        id: 'hera',
        name: 'Hera',
        persona: 'p',
        task: 't',
        brand: 'claude',
        memory_read_scopes: '["projects"]',
        created_at: now,
        updated_at: now,
      })
      .run();
    db.insert(projects)
      .values({
        name: 'Amadeus',
        repo_path: '/tmp/amadeus',
        vault_note: 'Amadeus',
      })
      .run();
    db.insert(skills)
      .values({
        id: 'calendar',
        name: 'Calendar',
        description: 'Takvim',
        type: 'mcp',
        source: 'authored',
        connection: '{}',
        active: true,
        created_at: now,
        updated_at: now,
      })
      .run();
    db.insert(agentSkills)
      .values({ agent_id: 'hera', skill_id: 'calendar' })
      .run();
  });

  afterEach(() => jest.restoreAllMocks());

  it('grounds the AI draft in real projects and agent permissions', async () => {
    global.fetch = jest
      .fn()
      .mockResolvedValue({
        ok: true,
        json: async () => ({
          output: JSON.stringify({
            name: 'Sabah planı',
            prompt: 'İşleri çıkar',
            trigger_config: { type: 'daily', at: '09:00' },
            project_id: 999,
            source_keys: [
              'open_work',
              'memory:projects',
              'memory:secret',
              'skill:calendar',
              'skill:fake',
            ],
            delivery_targets: [
              { type: 'agent_chat' },
              { type: 'connector', skill_id: 'fake', destination: '#x' },
            ],
          }),
        }),
      }) as unknown as typeof fetch;

    const draft = await service.draft('Her sabah işlerimi çıkar', 'hera');

    expect(draft.project_id).toBeNull();
    expect(draft.sources).toEqual([
      { type: 'open_work' },
      { type: 'memory', scope: 'projects' },
      { type: 'skill', skill_id: 'calendar' },
    ]);
    expect(draft.delivery_targets).toEqual([{ type: 'agent_chat' }]);
  });

  it('routes the draft through the selected agent brand and includes only allowed choices', async () => {
    const fetchMock = jest
      .fn()
      .mockResolvedValue({
        ok: true,
        json: async () => ({
          output:
            '{"name":"X","prompt":"Y","trigger_config":{"type":"daily","at":"10:00"},"project_id":1,"source_keys":[],"delivery_targets":[]}',
        }),
      });
    global.fetch = fetchMock as unknown as typeof fetch;

    await service.draftInput({
      text: 'Yarın sabah bir rutin kur',
      agent_id: 'hera',
      time_zone: 'Europe/Istanbul',
    });

    const body = JSON.parse(fetchMock.mock.calls[0][1].body as string);
    expect(body.brand).toBe('claude');
    expect(body.prompt).toContain('"id":"calendar"');
    expect(body.prompt).toContain('"projects"');
    expect(body.prompt).toContain('Kullanıcının saat dilimi: Europe/Istanbul');
    expect(body.prompt).toMatch(/Referans zaman \(UTC\): \d{4}-\d{2}-\d{2}T/);
    expect(body.prompt).toContain(
      'Zamanlama şekli örneği: {"type":"daily","at":"09:00"}',
    );
    expect(body.prompt).toContain(
      '"type":"event","name":"email.received","source_skill_id"',
    );
    expect(body.prompt).toContain(
      '"trigger_config":<zamanlama, olay veya durum şekli>',
    );
  });

  it('returns an editable manual fallback when the gateway or JSON fails', async () => {
    global.fetch = jest
      .fn()
      .mockRejectedValue(new Error('offline')) as unknown as typeof fetch;
    const draft = await service.draft('Her gün kontrol et', 'hera');
    expect(draft.prompt).toBe('Her gün kontrol et');
    expect(draft.warning).toMatch(/elle/);
    expect(draft.delivery_targets).toEqual([{ type: 'agent_chat' }]);
  });

  it('rejects blank text and unavailable agents before calling AI', async () => {
    await expect(service.draftInput(null)).rejects.toBeInstanceOf(
      BadRequestException,
    );
    await expect(
      service.draftInput({ text: 'rutin', agent_id: 'hera', time_zone: 'Mars' }),
    ).rejects.toBeInstanceOf(BadRequestException);
    await expect(service.draft(' ', 'hera')).rejects.toBeInstanceOf(
      BadRequestException,
    );
    await expect(service.draft('rutin', 'yok')).rejects.toBeInstanceOf(
      NotFoundException,
    );
  });

  it('applies a sourced email event draft only for an allowed skill', async () => {
    global.fetch = jest.fn().mockResolvedValue({
      ok: true,
      json: async () => ({
        output: JSON.stringify({
          name: 'Fatura uyarısı',
          prompt: 'Faturayı özetle',
          trigger_config: {
            type: 'event',
            name: 'email.received',
            source_skill_id: 'calendar',
            filters: { sender: 'alice@example.com', subject_contains: 'fatura' },
          },
          project_id: 1,
          source_keys: [],
          delivery_targets: [{ type: 'agent_chat' }],
        }),
      }),
    }) as unknown as typeof fetch;

    const draft = await service.draft(
      'Alice fatura maili gelince haber ver',
      'hera',
    );

    expect(draft.trigger_config).toEqual({
      type: 'event',
      name: 'email.received',
      source_skill_id: 'calendar',
      filters: { sender: 'alice@example.com', subject_contains: 'fatura' },
    });
    expect(draft.sources).toEqual([{ type: 'skill', skill_id: 'calendar' }]);
    expect(draft.warning).toBeUndefined();
  });

  it('applies an unread status draft only for an allowed skill', async () => {
    global.fetch = jest.fn().mockResolvedValue({
      ok: true,
      json: async () => ({
        output: JSON.stringify({
          name: 'Okunmamış fatura',
          prompt: 'Hatırlat',
          trigger_config: {
            type: 'status',
            name: 'email.unread',
            source_skill_id: 'calendar',
            every_minutes: 60,
            remind_while_true: true,
            filters: { sender: 'alice@example.com' },
          },
          project_id: 1,
          source_keys: [],
          delivery_targets: [{ type: 'agent_chat' }],
        }),
      }),
    }) as unknown as typeof fetch;

    const draft = await service.draft(
      'Okunmamış faturalarımı hatırlat',
      'hera',
    );

    expect(draft.trigger_config).toEqual({
      type: 'status',
      name: 'email.unread',
      source_skill_id: 'calendar',
      every_minutes: 60,
      remind_while_true: true,
      filters: { sender: 'alice@example.com' },
    });
    expect(draft.sources).toEqual([{ type: 'skill', skill_id: 'calendar' }]);
  });

  it('falls back to a schedule when the event source is not allowed', async () => {
    global.fetch = jest.fn().mockResolvedValue({
      ok: true,
      json: async () => ({
        output: JSON.stringify({
          name: 'Sahte kaynak',
          prompt: 'X',
          trigger_config: {
            type: 'event',
            name: 'email.received',
            source_skill_id: 'gmail',
          },
          project_id: 1,
          source_keys: [],
          delivery_targets: [],
        }),
      }),
    }) as unknown as typeof fetch;

    const draft = await service.draft('Gmail gelince yaz', 'hera');
    expect(draft.trigger_config).toEqual({ type: 'daily', at: '09:00' });
    expect(draft.warning).toBe(
      'Olay kaynağı izinli değil; zamanlama olarak düzenle.',
    );
  });

  it('falls back with a distinct warning when the event draft has no source', async () => {
    global.fetch = jest.fn().mockResolvedValue({
      ok: true,
      json: async () => ({
        output: JSON.stringify({
          name: 'Legacy olay',
          prompt: 'X',
          trigger_config: { type: 'event', name: 'task.finished' },
          project_id: 1,
          source_keys: [],
          delivery_targets: [],
        }),
      }),
    }) as unknown as typeof fetch;

    const draft = await service.draft('Görev bitince yaz', 'hera');
    expect(draft.trigger_config).toEqual({ type: 'daily', at: '09:00' });
    expect(draft.warning).toBe(
      'Kaynaklı e-posta olayı yok; zamanlama olarak düzenle.',
    );
  });
});
