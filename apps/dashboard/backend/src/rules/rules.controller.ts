import {
  BadRequestException,
  Body,
  Controller,
  Delete,
  Get,
  Headers,
  HttpCode,
  HttpStatus,
  Param,
  Patch,
  Post,
  Put,
  Query,
  Req,
} from '@nestjs/common';
import type { AuthenticatedRequest } from '../devices/auth-identity';
import { requestIdentity } from '../devices/auth-identity';
import { parseRuleId } from './parse-id';
import { RuleDraftService } from './rule-draft.service';
import {
  RulesService,
  type CreateRuleInput,
  type EventInput,
  type PatchRuleInput,
} from './rules.service';

@Controller('rules')
export class RulesController {
  constructor(
    private readonly rules: RulesService,
    private readonly drafts: RuleDraftService,
  ) {}

  @Get()
  list() {
    return this.rules.list();
  }

  @Post()
  create(@Body() body: CreateRuleInput, @Req() request: AuthenticatedRequest) {
    return this.rules.create(body, new Date(), requestIdentity(request));
  }

  @Post('draft-from-text')
  draftFromText(@Body() body: unknown) {
    return this.drafts.draftInput(body);
  }

  @Get('runs/summary')
  runSummary(
    @Query('day_starts') dayStarts?: string,
  ) {
    return this.rules.listRunSummary(dayStarts);
  }

  @Get(':id')
  get(@Param('id') id: string) {
    return this.rules.getPublic(parseRuleId(id));
  }

  @Patch(':id')
  patch(
    @Param('id') id: string,
    @Body() body: PatchRuleInput,
    @Req() request: AuthenticatedRequest,
  ) {
    return this.rules.patch(
      parseRuleId(id),
      body,
      new Date(),
      requestIdentity(request),
    );
  }

  /** Only the switch: the one edit a phone may make over the link to a computer. */
  @Put(':id/enabled')
  setEnabled(
    @Param('id') id: string,
    @Body() body: { enabled?: unknown } | null,
    @Req() request: AuthenticatedRequest,
  ) {
    if (typeof body?.enabled !== 'boolean') {
      throw new BadRequestException('enabled true ya da false olmalı');
    }
    return this.rules.patch(
      parseRuleId(id),
      { enabled: body.enabled },
      new Date(),
      requestIdentity(request),
    );
  }

  @Delete(':id')
  remove(@Param('id') id: string, @Req() request: AuthenticatedRequest) {
    return this.rules.remove(parseRuleId(id), requestIdentity(request));
  }

  @Post(':id/run')
  run(
    @Req() request: AuthenticatedRequest,
    @Param('id') id: string,
    @Headers('idempotency-key') idempotencyKey?: string,
  ) {
    return this.rules.runNow(
      parseRuleId(id),
      idempotencyKey,
      requestIdentity(request),
    );
  }

  @Get(':id/runs/:runId/output')
  runOutput(@Param('id') id: string, @Param('runId') runId: string) {
    return this.rules.getRunOutput(parseRuleId(id), parseRuleId(runId));
  }

  @Get(':id/runs')
  runs(
    @Param('id') id: string,
    @Query('cursor') cursor?: string,
    @Query('limit') limit?: string,
  ) {
    return this.rules.listRuns(parseRuleId(id), cursor, limit);
  }
}

@Controller('events')
export class EventsController {
  constructor(private readonly rules: RulesService) {}

  @Post()
  @HttpCode(HttpStatus.OK)
  emit(@Body() body: EventInput) {
    return this.rules.receiveEvent(body);
  }
}
