// Side-effect module: import it FIRST in the entry point. It lives apart from
// secret-env.ts so that module stays free of side effects when imported.
import { secureProcessEnvironment } from './secret-env';

secureProcessEnvironment();
