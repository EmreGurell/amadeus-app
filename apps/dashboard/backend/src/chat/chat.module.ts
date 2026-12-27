import { Module } from '@nestjs/common';
import { ChatAttachmentReleaseController } from './chat-attachment-release.controller';
import { ChatController } from './chat.controller';
import { ChatService } from './chat.service';

@Module({
  controllers: [ChatController, ChatAttachmentReleaseController],
  providers: [ChatService],
})
export class ChatModule {}
