import { MemoryService } from './memory.service';

describe('MemoryService', () => {
  let service: MemoryService;
  let fetchMock: jest.Mock;

  beforeEach(() => {
    service = new MemoryService();
    fetchMock = jest.fn();
    global.fetch = fetchMock as unknown as typeof fetch;
    delete process.env.AMADEUS_GATEWAY_URL;
    delete process.env.AMADEUS_GATEWAY_TOKEN;
  });

  it('pending() fetches the gateway pending list', async () => {
    fetchMock.mockResolvedValue({ ok: true, json: async () => [{ id: '1', kind: 'vault_write', proposed_content: 'x', status: 'pending', created_at: 'now' }] });

    const result = await service.pending();

    expect(fetchMock).toHaveBeenCalledWith('http://localhost:8080/v1/memory/pending', { headers: {} });
    expect(result).toHaveLength(1);
    expect(result[0].id).toBe('1');
  });

  it('decide(id, true) posts to /v1/memory/approve', async () => {
    fetchMock.mockResolvedValue({ ok: true, json: async () => ({ id: '1', status: 'approved' }) });

    await service.decide('1', true);

    expect(fetchMock).toHaveBeenCalledWith(
      'http://localhost:8080/v1/memory/approve',
      expect.objectContaining({ method: 'POST', body: JSON.stringify({ id: '1' }) }),
    );
  });

  it('decide(id, false) posts to /v1/memory/reject', async () => {
    fetchMock.mockResolvedValue({ ok: true, json: async () => ({ id: '1', status: 'rejected' }) });

    await service.decide('1', false);

    expect(fetchMock).toHaveBeenCalledWith('http://localhost:8080/v1/memory/reject', expect.anything());
  });

  it('throws when the gateway responds with an error status', async () => {
    fetchMock.mockResolvedValue({ ok: false, status: 500, text: async () => 'boom' });
    await expect(service.pending()).rejects.toThrow('Gateway rejected pending list (500)');
  });

  it('vaultKanban() fetches without a project query when none is given', async () => {
    fetchMock.mockResolvedValue({ ok: true, json: async () => [] });

    await service.vaultKanban();

    expect(fetchMock).toHaveBeenCalledWith('http://localhost:8080/v1/vault/kanban', { headers: {} });
  });

  it('vaultKanban(project) encodes the project filter as a query param', async () => {
    fetchMock.mockResolvedValue({ ok: true, json: async () => [{ id: 'a', title: 'Tasks paneli', priority: '🔴', section: 'In Progress' }] });

    const result = await service.vaultKanban('[[Projects/Amadeus]]');

    expect(fetchMock).toHaveBeenCalledWith(
      `http://localhost:8080/v1/vault/kanban?project=${encodeURIComponent('[[Projects/Amadeus]]')}`,
      { headers: {} },
    );
    expect(result[0].title).toBe('Tasks paneli');
  });

  it('vaultDailyTasks() fetches the daily list', async () => {
    fetchMock.mockResolvedValue({ ok: true, json: async () => [{ id: 'b', text: 'bir görev' }] });

    const result = await service.vaultDailyTasks();

    expect(fetchMock).toHaveBeenCalledWith('http://localhost:8080/v1/vault/daily-tasks', { headers: {} });
    expect(result[0].text).toBe('bir görev');
  });

  it('completeVaultTask() posts source and id', async () => {
    fetchMock.mockResolvedValue({ ok: true, json: async () => ({ proposal_id: 'p1', status: 'pending' }) });

    const result = await service.completeVaultTask('kanban', 'abc123');

    expect(fetchMock).toHaveBeenCalledWith(
      'http://localhost:8080/v1/vault/tasks/complete',
      expect.objectContaining({ method: 'POST', body: JSON.stringify({ source: 'kanban', id: 'abc123' }) }),
    );
    expect(result.proposal_id).toBe('p1');
  });

  it('completeVaultTask() throws with the gateway error on a non-ok response', async () => {
    fetchMock.mockResolvedValue({ ok: false, status: 404, text: async () => 'not found' });

    await expect(service.completeVaultTask('kanban', 'x')).rejects.toThrow('Gateway rejected complete request (404)');
  });

  it('vaultSyncStatus() fetches the gateway vault sync status', async () => {
    fetchMock.mockResolvedValue({ ok: true, json: async () => ({ last_synced_at: '2026-08-22T23:10:00+03:00' }) });

    const result = await service.vaultSyncStatus();

    expect(fetchMock).toHaveBeenCalledWith('http://localhost:8080/v1/vault/sync-status', { headers: {} });
    expect(result).toEqual({ last_synced_at: '2026-08-22T23:10:00+03:00' });
  });

  it('vaultSyncStatus() throws when the gateway rejects the request', async () => {
    fetchMock.mockResolvedValue({ ok: false, status: 500, text: async () => 'boom' });

    await expect(service.vaultSyncStatus()).rejects.toThrow('Gateway rejected vault sync status (500)');
  });
});
