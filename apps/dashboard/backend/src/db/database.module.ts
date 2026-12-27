import { Global, Module } from '@nestjs/common';
import { createDb } from './client';

export const DB = Symbol('DB');

// @Global() so any feature module can @Inject(DB) without re-importing
// DatabaseModule everywhere - there's only ever one DB connection per
// process (better-sqlite3 is a single-file, single-connection driver).
@Global()
@Module({
  providers: [
    {
      provide: DB,
      useFactory: () => createDb(),
    },
  ],
  exports: [DB],
})
export class DatabaseModule {}
