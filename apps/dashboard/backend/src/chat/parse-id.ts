import { BadRequestException } from '@nestjs/common';

// Same hand-rolled parse+400 convention as projects/parse-id.ts - no
// ParseIntPipe wired up elsewhere in this codebase.
export function parseChatSessionId(raw: string): number {
  const id = Number(raw);
  if (!Number.isInteger(id) || id < 1) {
    throw new BadRequestException(`Geçersiz sohbet id: ${raw}`);
  }
  return id;
}
