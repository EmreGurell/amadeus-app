import { Injectable } from '@nestjs/common';
import { gatewayAuthHeaders, gatewayUrl } from '../gateway-client';

export interface Proposal {
  id: string;
  kind: 'vault_write' | 'vault_task_complete';
  proposed_content: string;
  status: 'pending' | 'approved' | 'rejected';
  created_at: string;
  decided_at?: string;
}

// KanbanItem/DailyTask mirror the gateway's vaulttasks.KanbanItem/DailyTask
// JSON shape (internal/memory/vaulttasks, Amadeus#10) - id/title/priority/
// section and id/text respectively.
export interface KanbanItem {
  id: string;
  title: string;
  priority: string;
  section: string;
}

export interface DailyTask {
  id: string;
  text: string;
}

export interface VaultTaskCompleteResult {
  proposal_id: string;
  status: string;
}

// Mirrors the gateway's vaultSyncStatusResponse (internal/httpapi,
// Amadeus#12).
export interface VaultSyncStatus {
  last_synced_at: string | null;
}

@Injectable()
export class MemoryService {
  async pending(): Promise<Proposal[]> {
    const res = await fetch(`${gatewayUrl()}/v1/memory/pending`, { headers: gatewayAuthHeaders() });
    if (!res.ok) {
      throw new Error(`Gateway rejected pending list (${res.status}): ${await res.text()}`);
    }
    return (await res.json()) as Proposal[];
  }

  async decide(id: string, approve: boolean): Promise<Proposal> {
    const path = approve ? '/v1/memory/approve' : '/v1/memory/reject';
    const res = await fetch(`${gatewayUrl()}${path}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...gatewayAuthHeaders() },
      body: JSON.stringify({ id }),
    });
    if (!res.ok) {
      throw new Error(`Gateway rejected decision (${res.status}): ${await res.text()}`);
    }
    return (await res.json()) as Proposal;
  }

  // Amadeus#10: thin proxies to the gateway's GET/POST /v1/vault/* endpoints
  // - same "renderer talks to backendUrl, backend holds the gateway token"
  // shape as pending()/decide() above, not a new pattern.
  async vaultKanban(project?: string): Promise<KanbanItem[]> {
    const qs = project ? `?project=${encodeURIComponent(project)}` : '';
    const res = await fetch(`${gatewayUrl()}/v1/vault/kanban${qs}`, { headers: gatewayAuthHeaders() });
    if (!res.ok) {
      throw new Error(`Gateway rejected vault kanban list (${res.status}): ${await res.text()}`);
    }
    return (await res.json()) as KanbanItem[];
  }

  async vaultDailyTasks(): Promise<DailyTask[]> {
    const res = await fetch(`${gatewayUrl()}/v1/vault/daily-tasks`, { headers: gatewayAuthHeaders() });
    if (!res.ok) {
      throw new Error(`Gateway rejected daily tasks list (${res.status}): ${await res.text()}`);
    }
    return (await res.json()) as DailyTask[];
  }

  async completeVaultTask(source: 'kanban' | 'daily', id: string): Promise<VaultTaskCompleteResult> {
    const res = await fetch(`${gatewayUrl()}/v1/vault/tasks/complete`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...gatewayAuthHeaders() },
      body: JSON.stringify({ source, id }),
    });
    if (!res.ok) {
      throw new Error(`Gateway rejected complete request (${res.status}): ${await res.text()}`);
    }
    return (await res.json()) as VaultTaskCompleteResult;
  }

  // Amadeus#12: dashboard's "Bellek" panel's vault-sync row.
  async vaultSyncStatus(): Promise<VaultSyncStatus> {
    const res = await fetch(`${gatewayUrl()}/v1/vault/sync-status`, { headers: gatewayAuthHeaders() });
    if (!res.ok) {
      throw new Error(`Gateway rejected vault sync status (${res.status}): ${await res.text()}`);
    }
    return (await res.json()) as VaultSyncStatus;
  }
}
