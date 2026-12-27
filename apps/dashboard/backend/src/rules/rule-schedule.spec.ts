import { computeNextRunAt } from './rule-schedule';

describe('rule schedule calculations', () => {
  const originalTimezone = process.env.TZ;

  beforeAll(() => {
    process.env.TZ = 'Pacific/Honolulu';
  });

  afterAll(() => {
    if (originalTimezone === undefined) delete process.env.TZ;
    else process.env.TZ = originalTimezone;
  });

  it('calculates interval independently of the server timezone', () => {
    const next = computeNextRunAt(
      { type: 'interval', every_minutes: 15 },
      'Europe/Istanbul',
      new Date('2026-01-01T00:00:00.000Z'),
    );
    expect(next?.toISOString()).toBe('2026-01-01T00:15:00.000Z');
  });

  it('calculates daily in the rule timezone', () => {
    const next = computeNextRunAt(
      { type: 'daily', at: '09:00' },
      'Europe/Istanbul',
      new Date('2026-01-01T00:00:00.000Z'),
    );
    expect(next?.toISOString()).toBe('2026-01-01T06:00:00.000Z');
  });

  it('calculates weekly in the rule timezone', () => {
    const next = computeNextRunAt(
      { type: 'weekly', days: ['mon', 'thu'], at: '09:00' },
      'Europe/Istanbul',
      new Date('2026-01-01T07:00:00.000Z'),
    );
    expect(next?.toISOString()).toBe('2026-01-05T06:00:00.000Z');
  });

  it('uses the absolute instant for once', () => {
    const next = computeNextRunAt(
      { type: 'once', at: '2026-04-02T09:30:00+03:00' },
      'Europe/Istanbul',
      new Date('2026-04-01T00:00:00.000Z'),
    );
    expect(next?.toISOString()).toBe('2026-04-02T06:30:00.000Z');
  });

  it('moves a nonexistent DST wall time to the next valid minute', () => {
    const next = computeNextRunAt(
      { type: 'daily', at: '02:30' },
      'America/New_York',
      new Date('2026-03-08T05:00:00.000Z'),
    );
    expect(next?.toISOString()).toBe('2026-03-08T07:00:00.000Z');
  });

  it('fires an ambiguous DST wall time only once', () => {
    const first = computeNextRunAt(
      { type: 'daily', at: '01:30' },
      'America/New_York',
      new Date('2026-11-01T04:00:00.000Z'),
    );
    expect(first?.toISOString()).toBe('2026-11-01T05:30:00.000Z');

    const next = computeNextRunAt(
      { type: 'daily', at: '01:30' },
      'America/New_York',
      new Date('2026-11-01T05:31:00.000Z'),
    );
    expect(next?.toISOString()).toBe('2026-11-02T06:30:00.000Z');
  });
});
