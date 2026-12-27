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
  TelegramChannel,
  type TelegramStatus,
  type TelegramTestResult,
} from './telegram-channel';

// The real body is two short strings; the global JSON parser allows far more.
const BODY_MAX_BYTES = 1024;

// H7.3b-1: set up the Telegram bot channel from the UI. Every route is the
// owner's alone (a user session): a paired phone, the service / runner token
// or the reviewer credential could otherwise redirect or silence the person's
// notifications. No response carries the token or the chat id.
@Controller('push/telegram')
export class TelegramController {
  constructor(private readonly telegram: TelegramChannel) {}

  @Get()
  status(@Req() req: AuthenticatedRequest): TelegramStatus {
    userId(req);
    return this.telegram.status();
  }

  @Put()
  @HttpCode(HttpStatus.OK)
  configure(
    @Req() req: AuthenticatedRequest,
    @Body() body: unknown,
  ): TelegramStatus {
    userId(req);
    const declared = Number(req.headers['content-length'] ?? 0);
    if (
      declared > BODY_MAX_BYTES ||
      Buffer.byteLength(JSON.stringify(body ?? null)) > BODY_MAX_BYTES
    ) {
      throw new PayloadTooLargeException('Gövde çok büyük');
    }
    return this.telegram.configure(body);
  }

  @Delete()
  @HttpCode(HttpStatus.OK)
  clear(@Req() req: AuthenticatedRequest): { ok: true } {
    userId(req);
    this.telegram.clear();
    return { ok: true };
  }

  @Post('test')
  @HttpCode(HttpStatus.OK)
  test(@Req() req: AuthenticatedRequest): Promise<TelegramTestResult> {
    userId(req);
    return this.telegram.test();
  }
}
