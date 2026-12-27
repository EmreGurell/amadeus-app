import { Test } from '@nestjs/testing';
import { DatabaseModule } from '../db/database.module';
import { EventsModule } from '../events/events.module';
import { PluginsController } from './plugins.controller';
import { PluginsModule } from './plugins.module';

describe('PluginsModule', () => {
  const previous = process.env.AMADEUS_DASHBOARD_DB_PATH;
  afterEach(() => {
    if (previous === undefined) delete process.env.AMADEUS_DASHBOARD_DB_PATH;
    else process.env.AMADEUS_DASHBOARD_DB_PATH = previous;
  });

  it('wires up and starts', async () => {
    process.env.AMADEUS_DASHBOARD_DB_PATH = ':memory:';
    const module = await Test.createTestingModule({ imports: [DatabaseModule, EventsModule, PluginsModule] }).compile();
    await module.init();
    expect(await module.get(PluginsController).list()).toEqual([]);
    await module.close();
  });
});
