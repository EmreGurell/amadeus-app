import {
  Body,
  Controller,
  Get,
  HttpCode,
  HttpStatus,
  Param,
  Patch,
  Post,
  Query,
  Req,
  Res,
} from '@nestjs/common';
import type { Response } from 'express';
import {
  TasksService,
  type ClaimTaskInput,
  type CreateTaskInput,
  type HeartbeatTaskInput,
  type PatchTaskInput,
} from './tasks.service';
import { parseTaskId } from './parse-id';
import {
  ReviewerOnly,
  requestIdentity,
  type AuthenticatedRequest,
} from '../devices/auth-identity';

// Auth is applied globally now (AppModule's APP_GUARD), not per-controller -
// see app.module.ts's comment for why (Amadeus#7 puts this whole app on an
// internet-reachable VPS instance).
@Controller('tasks')
export class TasksController {
  constructor(private readonly tasks: TasksService) {}

  @Get()
  list(@Query('status') status?: string) {
    return this.tasks.list(status);
  }

  @Get('verification-profiles')
  verificationProfiles() {
    return this.tasks.verificationProfiles();
  }

  @Get(':id')
  get(@Param('id') id: string) {
    const task = this.tasks.get(parseTaskId(id));
    return { ...task, silent_result: this.tasks.silentResult(task) };
  }

  @Get(':id/diff')
  diff(@Param('id') id: string) {
    return this.tasks.diff(parseTaskId(id));
  }

  @Post()
  create(@Body() body: CreateTaskInput) {
    return this.tasks.create(body);
  }

  @Post('claim')
  @HttpCode(HttpStatus.OK)
  claim(
    @Body() body: ClaimTaskInput,
    @Req() request: AuthenticatedRequest,
    @Res({ passthrough: true }) response: Response,
  ) {
    const task = this.tasks.claim(body, new Date(), requestIdentity(request));
    if (!task) response.status(HttpStatus.NO_CONTENT);
    return task;
  }

  @Post(':id/heartbeat')
  heartbeat(@Param('id') id: string, @Body() body: HeartbeatTaskInput) {
    return this.tasks.heartbeat(parseTaskId(id), body);
  }

  // A short notice of a running automation, ahead of its review. Only the
  // credential that claimed the task may send one (PATCH still trusts the
  // body's runner_id alone); 200 also when the id is a repeat.
  @Post(':id/deliveries')
  @HttpCode(HttpStatus.OK)
  deliveries(
    @Param('id') id: string,
    @Body() body: unknown,
    @Req() request: AuthenticatedRequest,
  ) {
    return this.tasks.deliver(parseTaskId(id), body, requestIdentity(request));
  }

  @Post(':id/cancel')
  cancel(@Param('id') id: string) {
    return this.tasks.cancel(parseTaskId(id));
  }

  @Patch(':id')
  patch(@Param('id') id: string, @Body() body: PatchTaskInput) {
    return this.tasks.patch(parseTaskId(id), body);
  }

  @Post(':id/review')
  @ReviewerOnly()
  async review(
    @Param('id') id: string,
    @Body() body: import('./tasks.service').ReviewTaskInput,
  ) {
    return this.tasks.reviewAndCleanup(parseTaskId(id), body);
  }

  @Post(':id/worktree-cleanup')
  @ReviewerOnly()
  retryWorktreeCleanup(@Param('id') id: string) {
    return this.tasks.retryVerificationWorktreeCleanup(parseTaskId(id));
  }

  // Amadeus#27 6e-3: pushes to GitHub and opens a PR - a real, consequential
  // write to a shared remote, same trust level as review()/
  // retryWorktreeCleanup() (never the plain task credential diff()/GET
  // use, since those are read-only).
  @Post(':id/push')
  @ReviewerOnly()
  push(@Param('id') id: string) {
    return this.tasks.push(parseTaskId(id));
  }
}
