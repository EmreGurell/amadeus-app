import {
  BadRequestException,
  Body,
  Controller,
  Delete,
  Get,
  Param,
  Post,
  Put,
  Query,
  Req,
} from '@nestjs/common';
import {
  requestIdentity,
  type AuthenticatedRequest,
} from '../devices/auth-identity';
import {
  ProjectsService,
  type CreateProjectInput,
  type UpdateProjectInput,
} from './projects.service';
import { parseProjectId } from './parse-id';

@Controller('projects')
export class ProjectsController {
  constructor(private readonly projects: ProjectsService) {}

  @Get()
  list() {
    return this.projects.list();
  }

  @Get(':id')
  get(@Param('id') id: string) {
    return this.projects.get(parseProjectId(id));
  }

  @Get(':id/recipe')
  exportRecipe(@Param('id') id: string, @Query('include_url') includeUrl?: string, @Query('include_instructions') includeInstructions?: string) {
    return this.projects.exportRecipe(parseProjectId(id), includeUrl === 'true', includeInstructions === 'true');
  }

  @Post('recipe/import')
  importRecipe(@Body() body: unknown) {
    return this.projects.importRecipe(body);
  }

  @Post()
  create(@Body() body: CreateProjectInput) {
    return this.projects.create(body);
  }

  @Put(':id')
  update(@Param('id') id: string, @Body() body: UpdateProjectInput) {
    return this.projects.update(parseProjectId(id), body);
  }

  @Delete(':id')
  remove(@Param('id') id: string) {
    this.projects.remove(parseProjectId(id));
    return { status: 'deleted' };
  }

  // Amadeus#27 6d-2: called by a gateway (never a browser/reviewer
  // session, see ProjectsService.cloneCredential) that found no local
  // clone of this project - environment_id is that gateway's own
  // -environment-id, naming which registered environment it is.
  @Post(':id/clone-credential')
  cloneCredential(
    @Param('id') id: string,
    @Body('environment_id') environmentId: string,
    @Req() req: AuthenticatedRequest,
  ) {
    if (typeof environmentId !== 'string' || !environmentId.trim()) {
      throw new BadRequestException('environment_id boş olamaz');
    }
    return this.projects.cloneCredential(
      parseProjectId(id),
      environmentId,
      requestIdentity(req),
    );
  }
}
