import { Body, Controller, Get, Post, Query } from '@nestjs/common';
import { MemoryService } from './memory.service';

@Controller('memory')
export class MemoryController {
  constructor(private readonly memory: MemoryService) {}

  @Get('pending')
  pending() {
    return this.memory.pending();
  }

  @Post('approve')
  approve(@Body('id') id: string) {
    return this.memory.decide(id, true);
  }

  @Post('reject')
  reject(@Body('id') id: string) {
    return this.memory.decide(id, false);
  }

  @Get('vault/kanban')
  vaultKanban(@Query('project') project?: string) {
    return this.memory.vaultKanban(project);
  }

  @Get('vault/daily-tasks')
  vaultDailyTasks() {
    return this.memory.vaultDailyTasks();
  }

  @Post('vault/tasks/complete')
  completeVaultTask(@Body('source') source: 'kanban' | 'daily', @Body('id') id: string) {
    return this.memory.completeVaultTask(source, id);
  }

  @Get('vault/sync-status')
  vaultSyncStatus() {
    return this.memory.vaultSyncStatus();
  }
}
