import {
  BadRequestException,
  Controller,
  Get,
  Query,
  Req,
} from '@nestjs/common';
import type { AuthenticatedRequest } from '../devices/auth-identity';
import { AuditService } from './audit.service';
import { userId } from './auth.controller';

function whole(raw: unknown, name: string): number | undefined {
  if (raw === undefined) return undefined;
  const value =
    typeof raw === 'string' && /^\d{1,9}$/.test(raw) ? Number(raw) : NaN;
  if (!Number.isSafeInteger(value) || value < 1) {
    throw new BadRequestException(`${name} must be a positive integer`);
  }
  return value;
}

// S4: the owner reads who signed in and when. A user session only: a paired
// device (the phone) cannot read it.
@Controller('auth/audit')
export class AuditController {
  constructor(private readonly audit: AuditService) {}

  @Get()
  list(
    @Query() query: { limit?: unknown; before?: unknown },
    @Req() req: AuthenticatedRequest,
  ) {
    userId(req);
    return this.audit.list(
      whole(query?.limit, 'limit'),
      whole(query?.before, 'before'),
    );
  }
}
