import { homedir } from 'node:os';
import { join } from 'node:path';

// The directory the backend keeps its local state in. The released desktop app
// names its own, so that it never shares one with a copy run from the source.
export function defaultDataDir(): string {
  return (
    process.env.AMADEUS_DATA_DIR || join(homedir(), '.amadeus', 'dashboard')
  );
}
