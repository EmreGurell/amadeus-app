import { BadRequestException, Body, Controller, Delete, Get, Param, Patch, Post, Put, Query } from '@nestjs/common';
import {
  ChatService,
  type ChatMessageItem,
  type CreateChatProjectInput,
  type CreateChatSessionInput,
  type PatchChatMessagesInput,
  type ReserveChatSessionInput,
  type UpdateChatProjectInput,
} from './chat.service';
import { parseChatSessionId } from './parse-id';

function parseChatProjectId(raw: string): number {
  const id = Number(raw);
  if (!Number.isSafeInteger(id) || id < 1) {
    throw new BadRequestException('Geçersiz sohbet projesi id');
  }
  return id;
}

@Controller()
export class ChatController {
  constructor(private readonly chat: ChatService) {}

  @Get('chat/sessions')
  list() {
    return this.chat.list();
  }

  // Keep the static route above the session-id routes below.
  @Get('chat/sessions/search')
  search(
    @Query('q') q: string,
    @Query('limit') limit?: string,
    @Query('agent_id') agentId?: string,
    // H4.1d, the gateway's recall only: scope=all, exclude_agent_ids,
    // exclude_cli_session_id. The desktop and mobile search send none.
    @Query('scope') scope?: string,
    @Query('exclude_agent_ids') excludeAgentIds?: string,
    @Query('exclude_cli_session_id') excludeCliSessionId?: string,
  ) {
    return this.chat.search(q, limit, agentId, {
      scope,
      exclude_agent_ids: excludeAgentIds,
      exclude_cli_session_id: excludeCliSessionId,
    });
  }

  @Post('chat/sessions')
  create(@Body() body: CreateChatSessionInput) {
    return this.chat.create(body);
  }

  // Static route first: it must not be read as a session id.
  @Post('chat/sessions/reserve')
  reserve(@Body() body: ReserveChatSessionInput) {
    return this.chat.reserve(body);
  }

  @Post('chat/sessions/:id/finalize')
  finalize(@Param('id') id: string, @Body() body: { cli_session_id?: unknown }) {
    return this.chat.finalize(parseChatSessionId(id), body ?? {});
  }

  @Patch('chat/sessions/:id')
  updateSession(@Param('id') id: string, @Body() body: { title?: unknown; chat_project_id?: unknown; approval_mode?: unknown; account_id?: unknown; archived?: unknown }) {
    return this.chat.updateSession(parseChatSessionId(id), body ?? {});
  }

  @Delete('chat/sessions/:id')
  remove(@Param('id') id: string) {
    this.chat.remove(parseChatSessionId(id));
    return { status: 'deleted' };
  }

  // Amadeus#19 Dilim 1.
  @Get('chat/sessions/:id/messages')
  getMessages(@Param('id') id: string) {
    return this.chat.getMessages(parseChatSessionId(id));
  }

  @Get('chat/sessions/:id/messages/snapshot')
  getMessagesSnapshot(@Param('id') id: string) {
    return this.chat.getMessagesSnapshot(parseChatSessionId(id));
  }

  @Put('chat/sessions/:id/messages')
  replaceMessages(@Param('id') id: string, @Body() body: ChatMessageItem[]) {
    const head = this.chat.replaceMessages(parseChatSessionId(id), body);
    return { status: 'ok', ...head };
  }

  // Incremental counterpart of the PUT above: only the tail from from_seq is
  // written, and the body stays small however long the conversation gets.
  @Patch('chat/sessions/:id/messages')
  patchMessages(@Param('id') id: string, @Body() body: PatchChatMessagesInput) {
    const head = this.chat.patchMessages(parseChatSessionId(id), body);
    return { status: 'ok', ...head };
  }

  @Get('chat-projects')
  listChatProjects() {
    return this.chat.listChatProjects();
  }

  @Get('chat-projects/:id/sessions')
  listChatProjectSessions(@Param('id') id: string) {
    return this.chat.listChatProjectSessions(parseChatProjectId(id));
  }

  @Get('chat-projects/:id')
  getChatProject(@Param('id') id: string) {
    return this.chat.getChatProject(parseChatProjectId(id));
  }

  @Post('chat-projects')
  createChatProject(@Body() body: CreateChatProjectInput) {
    return this.chat.createChatProject(body);
  }

  @Patch('chat-projects/:id')
  updateChatProject(@Param('id') id: string, @Body() body: UpdateChatProjectInput) {
    return this.chat.updateChatProject(parseChatProjectId(id), body);
  }

  @Post('chat-projects/:id/activity')
  touchChatProject(@Param('id') id: string) {
    this.chat.touchChatProject(parseChatProjectId(id));
    return { status: 'ok' };
  }

  @Delete('chat-projects/:id')
  removeChatProject(@Param('id') id: string) {
    this.chat.removeChatProject(parseChatProjectId(id));
    return { status: 'deleted' };
  }
}
