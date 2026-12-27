import { Module } from '@nestjs/common';
import { AgentsController } from './agents.controller';
import { AgentsService } from './agents.service';

@Module({
  controllers: [AgentsController],
  providers: [AgentsService],
  // Exported so SkillsModule can inject AgentsService (Amadeus#13) -
  // assign/unassign need to re-push an agent's current skill_ids to the
  // gateway, and AgentsService already owns that push logic.
  exports: [AgentsService],
})
export class AgentsModule {}
