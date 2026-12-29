// The backend's many small files as a few big ones. At every start Node would
// open some 1500 of them, and on Windows the virus scanner looks at each.
import { createRequire } from "node:module";
import { mkdirSync, readFileSync, readdirSync, realpathSync, rmSync, renameSync } from "node:fs";
import { dirname, join, relative } from "node:path";

/** Programs of their own; everything else in dist is part of one of them. */
const ENTRIES = ["main.js", "gmail/mcp/main.js", "auth/reset-password.cli.js", "auth/create-account.cli.js"];
/** Stay as they are: one loads its native half from its own folder, the other is only read when a PDF comes. */
const KEPT = ["better-sqlite3", "unpdf"];

export async function bundleBackend(folder, tools) {
  // esbuild names files by their real path.
  const at = realpathSync(folder);
  const { build } = createRequire(join(tools, "package.json"))("esbuild");
  const dist = join(at, "dist"), made = join(at, "bundled");
  const ownPlace = {
    name: "own-place",
    setup(on) {
      on.onLoad({ filter: /\.js$/ }, ({ path }) => {
        const file = relative(dist, path);
        if (file.startsWith("..")) return;
        // The path of the original file, seen from the one it ends up in.
        const entry = on.initialOptions.entryPoints[0];
        const from = JSON.stringify(relative(dirname(entry), dirname(path)).replaceAll("\\", "/"));
        const contents = readFileSync(path, "utf8")
          .replace(/\b__dirname\b/g, `require("node:path").join(__dirname, ${from})`)
          .replaceAll("require.main === module", String(path === entry));
        return { contents, loader: "js" };
      });
    },
  };
  // Nest asks for these and does without them.
  const optional = {
    name: "optional",
    setup(on) {
      on.onResolve({ filter: /^(@nestjs\/(microservices|websockets|platform-socket\.io)|class-(validator|transformer)|@fastify\/static)(\/|$)/ }, ({ path }) => ({ path, external: true }));
    },
  };
  for (const name of ENTRIES) {
    await build({ entryPoints: [join(dist, name)], outfile: join(made, name), bundle: true, platform: "node", format: "cjs", target: "node24",
      keepNames: true, external: KEPT, plugins: [ownPlace, optional], logLevel: "warning" });
  }
  // What is read as a file at run time stays beside them.
  for (const name of readdirSync(dist, { recursive: true })) {
    if (!/\.json$/.test(name)) continue;
    mkdirSync(dirname(join(made, name)), { recursive: true }); renameSync(join(dist, name), join(made, name));
  }
  rmSync(dist, { recursive: true }); renameSync(made, dist);
  const modules = join(at, "node_modules");
  for (const name of readdirSync(modules)) if (!KEPT.includes(name)) rmSync(join(modules, name), { recursive: true });
}
