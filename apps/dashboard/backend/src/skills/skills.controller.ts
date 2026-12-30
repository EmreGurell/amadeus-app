import { Body, Controller, Delete, Get, Param, Post, Put } from '@nestjs/common';
import { McpOAuthService, type FinishSignInInput } from './mcp-oauth.service';
import { SkillImportService } from './skill-import.service';
import {
  SkillsService,
  type CreateSkillInput,
  type UpdateSkillInput,
} from './skills.service';

export interface DetectGithubSkillInput {
  repo_url: string;
  ref?: string;
}

export interface DraftSkillFromTextInput {
  text: string;
}

@Controller('skills')
export class SkillsController {
  constructor(
    private readonly skillsService: SkillsService,
    private readonly skillImportService: SkillImportService,
    private readonly oauth: McpOAuthService,
  ) {}

  @Get()
  list() {
    return this.skillsService.list();
  }

  // Declared before the ":id" GET route below - not strictly required
  // (different HTTP method) but kept for readability, matching Nest's own
  // "static routes before dynamic ones" convention.
  @Post('github/detect')
  detectGithub(@Body() body: DetectGithubSkillInput) {
    return this.skillImportService.detect(body.repo_url, body.ref);
  }

  // M3 spec 3e ("Konuşmadan ve göstererek skill oluşturma") - declared
  // before ":id" for the same static-before-dynamic reason as github/detect.
  @Post('draft-from-text')
  draftFromText(@Body() body: DraftSkillFromTextInput) {
    return this.skillImportService.draftFromText(body.text);
  }

  // Signing in to a service in the browser instead of pasting a key.
  @Post('sign-in/start')
  startSignIn(@Body() body: { url: string; redirect_uri: string }) {
    return this.oauth.start(body);
  }

  @Post('sign-in/finish')
  finishSignIn(@Body() body: FinishSignInInput) {
    return this.oauth.finish(body);
  }

  @Get(':id')
  get(@Param('id') id: string) {
    return this.skillsService.get(id);
  }

  @Post()
  create(@Body() body: CreateSkillInput) {
    return this.skillsService.create(body);
  }

  @Put(':id')
  update(@Param('id') id: string, @Body() body: UpdateSkillInput) {
    return this.skillsService.update(id, body);
  }

  @Delete(':id')
  async remove(@Param('id') id: string) {
    await this.skillsService.remove(id);
    return { status: 'deleted' };
  }
}

// Assignment endpoints live under /agents/:agentId/skills rather than
// /skills/:id/agents - the frontend's AgentsPanel (Amadeus#9, later step)
// reads/writes assignment scoped to "this agent's skills", never the
// reverse direction, so the URL shape matches the one caller that exists.
@Controller('agents/:agentId/skills')
export class AgentSkillsController {
  constructor(private readonly skillsService: SkillsService) {}

  @Get()
  list(@Param('agentId') agentId: string) {
    return this.skillsService.listForAgent(agentId);
  }

  @Post(':skillId')
  assign(@Param('agentId') agentId: string, @Param('skillId') skillId: string) {
    return this.skillsService.assign(agentId, skillId);
  }

  @Delete(':skillId')
  async unassign(
    @Param('agentId') agentId: string,
    @Param('skillId') skillId: string,
  ) {
    await this.skillsService.unassign(agentId, skillId);
    return { status: 'unassigned' };
  }
}
