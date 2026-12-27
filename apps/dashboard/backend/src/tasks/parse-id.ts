import { BadRequestException } from '@nestjs/common';

// Same hand-rolled parse+400 as projects/parse-id.ts - no ParseIntPipe
// convention wired up anywhere in this codebase yet.
export function parseTaskId(raw: string): number {
  const id = Number(raw);
  if (!Number.isInteger(id) || id < 1) {
    throw new BadRequestException(`Geçersiz görev id: ${raw}`);
  }
  return id;
}
