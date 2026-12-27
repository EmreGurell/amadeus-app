import type { RoomsRepository } from '../domain/subagents.ts';
import { fixtureRoomMessages, fixtureRooms } from './fixtures/rooms-fixture.ts';

// Stand-in for the live rooms repository (see http-rooms-repository.ts) while the device allowlist has no room routes.
export function createFixtureRoomsRepository(): RoomsRepository {
  return {
    source: 'fixture',
    async list() { return fixtureRooms; },
    async messages(_config, roomId) { return fixtureRoomMessages[roomId] ?? []; },
  };
}
