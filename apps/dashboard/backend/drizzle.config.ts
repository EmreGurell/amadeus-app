import { defineConfig } from 'drizzle-kit';

// Schema-only diffing (drizzle-kit generate) - no live DB needed here, the
// actual file path is resolved at runtime in src/db/client.ts (defaults to
// ~/.amadeus/dashboard/dashboard.db, same directory TokenStoreService uses).
export default defineConfig({
  dialect: 'sqlite',
  schema: './src/db/schema.ts',
  out: './drizzle',
});
