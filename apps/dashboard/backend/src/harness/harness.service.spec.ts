import { HarnessService } from './harness.service';
import { HarnessController } from './harness.controller';

describe('HarnessService', () => {
  let service: HarnessService;
  let fetchMock: jest.Mock;

  beforeEach(() => {
    service = new HarnessService();
    fetchMock = jest.fn();
    global.fetch = fetchMock as unknown as typeof fetch;
    process.env.AMADEUS_GATEWAY_URL = 'http://gateway.test';
    process.env.AMADEUS_GATEWAY_TOKEN = 'machine-secret';
  });

  afterEach(() => {
    delete process.env.AMADEUS_GATEWAY_URL;
    delete process.env.AMADEUS_GATEWAY_TOKEN;
  });

  it('replays one session after the mobile cursor without exposing the gateway token', async () => {
    fetchMock.mockResolvedValue({
      ok: true,
      json: async () => ({ events: [{ seq: 42, type: 'assistant.message' }] }),
    });

    const result = await service.events('session/a', 40, 200);

    expect(fetchMock).toHaveBeenCalledWith(
      'http://gateway.test/v1/harness/events?session_id=session%2Fa&after_seq=40&limit=200',
      { headers: { Authorization: 'Bearer machine-secret' } },
    );
    expect(result).toEqual({
      events: [{ seq: 42, type: 'assistant.message' }],
      next_after_seq: 42,
      has_more: false,
    });
    expect(JSON.stringify(result)).not.toContain('machine-secret');
  });

  it('keeps the supplied cursor when no new event exists', async () => {
    fetchMock.mockResolvedValue({
      ok: true,
      json: async () => ({ events: [] }),
    });
    await expect(service.events('s1', 18, 200)).resolves.toMatchObject({
      events: [],
      next_after_seq: 18,
      has_more: false,
    });
  });

  it('marks a full page so the mobile client immediately requests the next page', async () => {
    fetchMock.mockResolvedValue({
      ok: true,
      json: async () => ({ events: [{ seq: 1 }, { seq: 2 }] }),
    });
    await expect(service.events('s1', 0, 2)).resolves.toMatchObject({
      next_after_seq: 2,
      has_more: true,
    });
  });

  it('reports an upstream replay failure as a gateway error', async () => {
    fetchMock.mockResolvedValue({
      ok: false,
      status: 500,
      text: async () => 'store unavailable',
    });
    await expect(service.events('s1', 0, 200)).rejects.toThrow(
      'Gateway rejected harness replay (500)',
    );
  });
});

describe('HarnessController', () => {
  it('validates the reconnect cursor before contacting the gateway', async () => {
    const events = jest.fn();
    const controller = new HarnessController({
      events,
    } as unknown as HarnessService);

    expect(() => controller.events('s1', '-1')).toThrow(
      'after_seq must be an integer >= 0',
    );
    expect(() => controller.events('s1', '0', '501')).toThrow(
      'limit must be at most 500',
    );
    expect(events).not.toHaveBeenCalled();
  });

  it('normalizes defaults for a reconnect request', async () => {
    const events = jest
      .fn()
      .mockResolvedValue({ events: [], next_after_seq: 0, has_more: false });
    const controller = new HarnessController({
      events,
    } as unknown as HarnessService);

    await controller.events('  mobile-session  ');

    expect(events).toHaveBeenCalledWith('mobile-session', 0, 200);
  });
});
