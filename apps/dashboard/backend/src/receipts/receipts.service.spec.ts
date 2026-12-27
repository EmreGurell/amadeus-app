import { ReceiptsService } from './receipts.service';

describe('ReceiptsService', () => {
  let service: ReceiptsService;
  let fetchMock: jest.Mock;

  beforeEach(() => {
    service = new ReceiptsService();
    fetchMock = jest.fn();
    global.fetch = fetchMock as unknown as typeof fetch;
    delete process.env.AMADEUS_GATEWAY_URL;
    delete process.env.AMADEUS_GATEWAY_TOKEN;
  });

  it('today() fetches the gateway receipts summary', async () => {
    const summary = { date: '2026-08-23', total_cost_usd: 1.23, attempt_count: 12 };
    fetchMock.mockResolvedValue({ ok: true, json: async () => summary });

    const result = await service.today();

    expect(fetchMock).toHaveBeenCalledWith('http://localhost:8080/v1/receipts/today', { headers: {} });
    expect(result).toEqual(summary);
  });

  it('todayAttempts() fetches the gateway attempt rows', async () => {
    const attempts = {
      attempts: [{
        timestamp: '2026-08-23T12:34:56Z', account_id: 'account-1', brand: 'claude', model: '',
        result: 'rate_limited', input_tokens: 0, output_tokens: 0, cost_usd: null,
      }],
      truncated: true,
    };
    fetchMock.mockResolvedValue({ ok: true, json: async () => attempts });

    const result = await service.todayAttempts();

    expect(fetchMock).toHaveBeenCalledWith('http://localhost:8080/v1/receipts/today/attempts', { headers: {} });
    expect(result).toEqual(attempts);
  });

  it('throws when the gateway responds with an error status', async () => {
    fetchMock.mockResolvedValue({ ok: false, status: 500, text: async () => 'boom' });

    await expect(service.today()).rejects.toThrow('Gateway rejected receipts summary (500)');
  });

  it('throws when the gateway rejects receipt attempts', async () => {
    fetchMock.mockResolvedValue({ ok: false, status: 502, text: async () => 'boom' });

    await expect(service.todayAttempts()).rejects.toThrow('Gateway rejected receipt attempts (502)');
  });
});
