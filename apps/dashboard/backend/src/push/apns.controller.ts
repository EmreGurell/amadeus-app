import {
  Body,
  Controller,
  Delete,
  Get,
  HttpCode,
  HttpStatus,
  PayloadTooLargeException,
  Post,
  Put,
  Req,
} from '@nestjs/common';
import { userId } from '../auth/auth.controller';
import type { AuthenticatedRequest } from '../devices/auth-identity';
import {
  ApnsChannel,
  type ApnsStatus,
  type ApnsTestResult,
} from './apns-channel';

// A .p8 key is about 250 bytes; the global JSON parser allows far more.
const BODY_MAX_BYTES = 8 * 1024;

// H7.3b-2: set up the Apple (iPhone) channel from the UI. Owner session only,
// like the Telegram routes: a paired phone or a runner token must not be able
// to swap or silence the person's notifications. No response carries the key.
@Controller('push/apns')
export class ApnsController {
  constructor(private readonly apns: ApnsChannel) {}

  @Get()
  status(@Req() req: AuthenticatedRequest): ApnsStatus {
    userId(req);
    return this.apns.status();
  }

  @Put()
  @HttpCode(HttpStatus.OK)
  configure(
    @Req() req: AuthenticatedRequest,
    @Body() body: unknown,
  ): ApnsStatus {
    userId(req);
    const declared = Number(req.headers['content-length'] ?? 0);
    if (
      declared > BODY_MAX_BYTES ||
      Buffer.byteLength(JSON.stringify(body ?? null)) > BODY_MAX_BYTES
    ) {
      throw new PayloadTooLargeException('Gövde çok büyük');
    }
    return this.apns.configure(body);
  }

  @Delete()
  @HttpCode(HttpStatus.OK)
  clear(@Req() req: AuthenticatedRequest): { ok: true } {
    userId(req);
    this.apns.clear();
    return { ok: true };
  }

  @Post('test')
  @HttpCode(HttpStatus.OK)
  test(@Req() req: AuthenticatedRequest): Promise<ApnsTestResult> {
    userId(req);
    return this.apns.test();
  }
}
