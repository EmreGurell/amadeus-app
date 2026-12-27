import { BadRequestException, Body, Controller, Get, Post } from '@nestjs/common';
import { ChatService } from './chat.service';

const ATTACHMENT_ID_PATTERN = /^[A-Za-z0-9_-]{32}$/;

function releaseIds(body: unknown): string[] {
  if (typeof body !== 'object' || body === null || !('ids' in body) || !Array.isArray(body.ids)) {
    throw new BadRequestException('ids dizi olmalı');
  }
  const ids: unknown[] = body.ids;
  if (ids.some((id) => typeof id !== 'string' || !ATTACHMENT_ID_PATTERN.test(id))) {
    throw new BadRequestException('attachment id geçersiz');
  }
  return [...new Set(ids as string[])];
}

@Controller('chat/attachments')
export class ChatAttachmentReleaseController {
  constructor(private readonly chat: ChatService) {}

  @Get('release-due')
  releaseDue() {
    return { ids: this.chat.releaseDueAttachments() };
  }

  @Post('release-queue')
  queueRelease(@Body() body: unknown) {
    this.chat.queueAttachmentRelease(releaseIds(body));
    return { status: 'ok' };
  }

  @Post('release-ack')
  acknowledge(@Body() body: unknown) {
    this.chat.acknowledgeReleasedAttachments(releaseIds(body));
    return { status: 'ok' };
  }
}
