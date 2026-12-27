import { Global, Module } from '@nestjs/common';
import { EventsController } from './events.controller';
import { EventsService } from './events.service';

// @Global() for the same reason DatabaseModule is: every feature module that
// writes a mirrored collection records an event, and threading an import
// through all of them buys nothing - there is one log per process.
@Global()
@Module({
  controllers: [EventsController],
  providers: [EventsService],
  exports: [EventsService],
})
export class EventsModule {}
