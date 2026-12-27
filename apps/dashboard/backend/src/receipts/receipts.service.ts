import { Injectable } from '@nestjs/common';
import { gatewayAuthHeaders, gatewayUrl } from '../gateway-client';

// Mirrors the gateway's receipt.Summary (internal/receipt, Amadeus#12).
export interface ReceiptsSummary {
  date: string;
  total_cost_usd: number;
  attempt_count: number;
}

export interface ReceiptAttempt {
  timestamp: string;
  account_id: string;
  brand: string;
  model: string;
  result: 'success' | 'rate_limited' | 'error';
  input_tokens: number;
  output_tokens: number;
  cost_usd: number | null;
}

export interface ReceiptsTodayAttempts {
  attempts: ReceiptAttempt[];
  truncated: boolean;
}

// Thin proxy to GET /v1/receipts/today - same shape as AccountsService.list()
// (Amadeus#11), dashboard's "Bugünkü maliyet" briefing cell (Amadeus#12).
@Injectable()
export class ReceiptsService {
  async today(): Promise<ReceiptsSummary> {
    const res = await fetch(`${gatewayUrl()}/v1/receipts/today`, { headers: gatewayAuthHeaders() });
    if (!res.ok) {
      throw new Error(`Gateway rejected receipts summary (${res.status}): ${await res.text()}`);
    }
    return (await res.json()) as ReceiptsSummary;
  }

  async todayAttempts(): Promise<ReceiptsTodayAttempts> {
    const res = await fetch(`${gatewayUrl()}/v1/receipts/today/attempts`, { headers: gatewayAuthHeaders() });
    if (!res.ok) {
      throw new Error(`Gateway rejected receipt attempts (${res.status}): ${await res.text()}`);
    }
    return (await res.json()) as ReceiptsTodayAttempts;
  }
}
