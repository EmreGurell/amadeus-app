import { Controller, Get } from '@nestjs/common';
import { SyncService } from './sync.service';

// Amadeus#27 6a-2. Read-only; guarded by the global guard like everything
// else (an environment polls it with its own token).
@Controller('sync')
export class SyncController {
  constructor(private readonly sync: SyncService) {}

  @Get('state')
  state() {
    return this.sync.state();
  }
}
