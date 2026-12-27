import { BadRequestException, Controller, Get, Query } from '@nestjs/common';
import { HarnessService } from './harness.service';

const DEFAULT_REPLAY_LIMIT = 200;
const MAX_REPLAY_LIMIT = 500;

@Controller('harness')
export class HarnessController {
  constructor(private readonly harness: HarnessService) {}

  @Get('events')
  events(
    @Query('session_id') sessionId?: string,
    @Query('after_seq') afterSeqRaw?: string,
    @Query('limit') limitRaw?: string,
  ) {
    if (!sessionId?.trim()) {
      throw new BadRequestException('session_id is required');
    }
    const afterSeq = parseInteger(afterSeqRaw, 'after_seq', 0, 0);
    const limit = parseInteger(limitRaw, 'limit', DEFAULT_REPLAY_LIMIT, 1);
    if (limit > MAX_REPLAY_LIMIT) {
      throw new BadRequestException(
        `limit must be at most ${MAX_REPLAY_LIMIT}`,
      );
    }
    return this.harness.events(sessionId.trim(), afterSeq, limit);
  }
}

function parseInteger(
  raw: string | undefined,
  name: string,
  fallback: number,
  minimum: number,
): number {
  if (raw === undefined || raw === '') return fallback;
  const value = Number(raw);
  if (!Number.isSafeInteger(value) || value < minimum) {
    throw new BadRequestException(`${name} must be an integer >= ${minimum}`);
  }
  return value;
}
