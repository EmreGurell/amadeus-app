import { BadRequestException } from '@nestjs/common';

export function parseRuleId(raw: string): number {
  if (!/^\d+$/.test(raw)) {
    throw new BadRequestException('Kural id pozitif bir tam sayı olmalı');
  }
  const id = Number(raw);
  if (!Number.isSafeInteger(id) || id < 1) {
    throw new BadRequestException('Kural id pozitif bir tam sayı olmalı');
  }
  return id;
}
