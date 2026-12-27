import { BadRequestException } from '@nestjs/common';

// Route params arrive as strings with no ParseIntPipe wired up elsewhere in
// this codebase (see github-auth/memory controllers) - kept consistent by
// doing the parse + 400 by hand instead of introducing a pipe convention
// for just this one module.
export function parseProjectId(raw: string): number {
  const id = Number(raw);
  if (!Number.isInteger(id) || id < 1) {
    throw new BadRequestException(`Geçersiz proje id: ${raw}`);
  }
  return id;
}
