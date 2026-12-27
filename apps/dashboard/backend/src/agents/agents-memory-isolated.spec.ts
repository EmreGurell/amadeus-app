import { BadRequestException } from '@nestjs/common';
import { createDb, type DrizzleDb } from '../db/client';
import { EventsService } from '../events/events.service';
import { AgentsService } from './agents.service';

// H4.1c: memory_isolated is an agent field like memory_write_policy -
// persisted, returned in every view, and sent to the gateway on every push
// (create, update, skills sync). Only a boolean is accepted.
describe('AgentsService memory_isolated', () => {
  let db: DrizzleDb;
  let service: AgentsService;
  let fetchMock: jest.Mock;

  const base = { name: 'Gizli', persona: 'p', task: 't', brand: 'claude' };
  const lastBody = () => JSON.parse(fetchMock.mock.calls.at(-1)![1].body);

  beforeEach(() => {
    db = createDb(':memory:');
    service = new AgentsService(db, new EventsService(db));
    fetchMock = jest.fn().mockResolvedValue({ ok: true, status: 200 });
    global.fetch = fetchMock as unknown as typeof fetch;
    delete process.env.AMADEUS_GATEWAY_URL;
    delete process.env.AMADEUS_GATEWAY_TOKEN;
  });

  it('defaults to false in the view and in the gateway push', async () => {
    const view = await service.create({ id: 'acik', ...base });
    expect(view.memory_isolated).toBe(false);
    expect(lastBody().memory_isolated).toBe(false);
    expect(service.get('acik').memory_isolated).toBe(false);
    expect(service.list()[0].memory_isolated).toBe(false);
  });

  it('create() persists true and pushes it to the gateway', async () => {
    const view = await service.create({ id: 'gizli', ...base, memory_isolated: true });
    expect(view.memory_isolated).toBe(true);
    expect(lastBody()).toMatchObject({ memory_isolated: true });
    expect(service.get('gizli').memory_isolated).toBe(true);
  });

  it('update() turns it on and off; an unrelated update and a skills sync re-send it', async () => {
    await service.create({ id: 'gizli', ...base });
    let view = await service.update('gizli', { memory_isolated: true });
    expect(view.memory_isolated).toBe(true);
    expect(lastBody().memory_isolated).toBe(true);

    view = await service.update('gizli', { name: 'Yeni ad' });
    expect(view.memory_isolated).toBe(true);
    expect(lastBody().memory_isolated).toBe(true);

    await service.pushSkillsSync('gizli');
    expect(lastBody().memory_isolated).toBe(true);

    view = await service.update('gizli', { memory_isolated: false });
    expect(view.memory_isolated).toBe(false);
    expect(lastBody().memory_isolated).toBe(false);
  });

  it.each([['true'], [1], [0], [null], [{}]])('rejects a non-boolean %p on create and update', async (value) => {
    await expect(
      service.create({ id: 'kotu', ...base, memory_isolated: value as unknown as boolean }),
    ).rejects.toThrow(BadRequestException);
    expect(service.list()).toHaveLength(0);

    await service.create({ id: 'iyi', ...base });
    fetchMock.mockClear();
    await expect(
      service.update('iyi', { memory_isolated: value as unknown as boolean }),
    ).rejects.toThrow(BadRequestException);
    expect(fetchMock).not.toHaveBeenCalled();
    expect(service.get('iyi').memory_isolated).toBe(false);
  });
});
