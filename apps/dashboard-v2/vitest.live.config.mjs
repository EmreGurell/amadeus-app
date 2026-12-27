// Opt-in canlı kontroller (tests/live/*.live.test.ts); varsayılan paketin dışındadır. Kullanım: G1_LIVE=1 npx vitest run -c vitest.live.config.mjs
import base from "./vitest.config.mjs";

export default { ...base, test: { ...base.test, environment: "node", include: ["tests/live/*.live.test.ts"] } };
