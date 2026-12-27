import './jest-setup-secrets';
import { mkdtempSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

// Every e2e spec file boots the real AppModule, which now includes
// DatabaseModule. Without this, that would create/seed a sqlite file at
// the default ~/.amadeus/dashboard/dashboard.db on whatever machine runs
// the tests - not something `npm run test:e2e` should do as a side effect.
// One temp dir per test file (Jest runs setupFiles per file), so parallel
// e2e files never share a DB either.
process.env.AMADEUS_DASHBOARD_DB_PATH = join(mkdtempSync(join(tmpdir(), 'amadeus-dashboard-e2e-')), 'dashboard.db');
