import { createDb, type DrizzleDb } from '../db/client';
import { agentSkills, agents, skills } from '../db/schema';
import { SyncService } from './sync.service';

describe('SyncService', () => {
  let db: DrizzleDb;
  let service: SyncService;
  const t0 = new Date('2026-09-17T10:00:00.000Z');

  beforeEach(() => {
    db = createDb(':memory:');
    service = new SyncService(db);
  });

  function addAgent(id: string, updated = t0) {
    db.insert(agents)
      .values({
        id,
        name: id,
        persona: '',
        task: '',
        brand: 'claude',
        extra_args: '[]',
        created_at: t0,
        updated_at: updated,
      } as never)
      .run();
  }

  it('is stable for an unchanged database and reports empty collections', () => {
    const a = service.state();
    const b = service.state();
    expect(a).toEqual(b);
    expect(a.agents.count).toBe(0);
    expect(a.agent_skills.count).toBe(0);
    expect(a.version).toMatch(/^[0-9a-f]{16}$/);
  });

  it('moves the version when a row is added, updated or assigned', () => {
    const v0 = service.state().version;
    addAgent('hera');
    const s1 = service.state();
    expect(s1.version).not.toBe(v0);
    expect(s1.agents.count).toBe(1);

    // Same-second content edit (updated_at unchanged) still moves the
    // version - the digest is over row content, not timestamps.
    db.update(agents).set({ name: 'Hera renamed' }).run();
    const s2 = service.state();
    expect(s2.version).not.toBe(s1.version);
    expect(s2.agents.count).toBe(1);

    db.insert(skills)
      .values({
        id: 'sk',
        name: 'sk',
        description: '',
        type: 'prompt',
        source: 'authored',
        content: 'x',
        created_at: t0,
        updated_at: t0,
      } as never)
      .run();
    db.insert(agentSkills).values({ agent_id: 'hera', skill_id: 'sk' }).run();
    const s3 = service.state();
    expect(s3.version).not.toBe(s2.version);
    expect(s3.agent_skills.count).toBe(1);

    db.delete(agentSkills).run();
    expect(service.state().agent_skills.digest).not.toBe(
      s3.agent_skills.digest,
    );

    // Delete the newest row and insert another in the same second: count
    // and max(updated_at) are identical, the version must still move.
    const s4 = service.state();
    db.delete(agents).run();
    addAgent('hades');
    const s5 = service.state();
    expect(s5.agents.count).toBe(s4.agents.count);
    expect(s5.version).not.toBe(s4.version);
  });
});
