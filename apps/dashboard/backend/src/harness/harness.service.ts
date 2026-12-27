import { BadGatewayException, Injectable } from '@nestjs/common';
import { gatewayAuthHeaders, gatewayUrl } from '../gateway-client';

interface HarnessEvent {
  seq: number;
  [key: string]: unknown;
}

interface GatewayReplayResponse {
  events?: HarnessEvent[];
}

export interface MobileReplayResponse {
  events: HarnessEvent[];
  next_after_seq: number;
  has_more: boolean;
}

@Injectable()
export class HarnessService {
  async events(
    sessionId: string,
    afterSeq: number,
    limit: number,
  ): Promise<MobileReplayResponse> {
    const query = new URLSearchParams({
      session_id: sessionId,
      after_seq: String(afterSeq),
      limit: String(limit),
    });
    const response = await fetch(`${gatewayUrl()}/v1/harness/events?${query}`, {
      headers: gatewayAuthHeaders(),
    });
    if (!response.ok) {
      const detail = await response.text();
      throw new BadGatewayException(
        `Gateway rejected harness replay (${response.status}): ${detail}`,
      );
    }
    const events =
      ((await response.json()) as GatewayReplayResponse).events ?? [];
    return {
      events,
      next_after_seq: events.at(-1)?.seq ?? afterSeq,
      has_more: events.length === limit,
    };
  }
}
