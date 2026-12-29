// Makes the `runtime` folder of a self-contained package: Node, the backend with
// its production modules, and the gateway. src-tauri/src/bundled.rs starts them.
//
//   node scripts/release/build-runtime.mjs [darwin-arm64 | darwin-x64 | win32-x64]
//
// macOS notarization wants every program inside signed: APPLE_SIGNING_IDENTITY
// ("-" when unset, enough for a test on this computer).
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { chmodSync, cpSync, existsSync, mkdirSync, readdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { bundleBackend } from "./bundle-backend.mjs";

const NODE = "v24.24.0";
// From https://nodejs.org/dist/<version>/SHASUMS256.txt; change both together.
const TARGETS = {
  "darwin-arm64": { archive: `node-${NODE}-darwin-arm64.tar.gz`, sha256: "a729e07b7a04780eaf657544ab0a6d6c25a64a06f835cbc4caf50d9fe4126e14", go: ["darwin", "arm64"] },
  "darwin-x64": { archive: `node-${NODE}-darwin-x64.tar.gz`, sha256: "584e8ea7a28ae61bd74d550c23883026b6febf7c0def35588a0ff62128875272", go: ["darwin", "amd64"] },
  "win32-x64": { archive: "win-x64/node.exe", sha256: "48d1892809ac34d21aed7b21b3fbf6d6a4273b34a6637215e02f2d8fcefcb38e", go: ["windows", "amd64"] },
};

const here = dirname(fileURLToPath(import.meta.url));
const root = resolve(here, "../..");
const target = process.argv[2] ?? `${process.platform}-${process.arch}`;
const spec = TARGETS[target];
if (!spec) throw new Error(`Bilinmeyen hedef: ${target} (${Object.keys(TARGETS).join(", ")})`);
const windows = target.startsWith("win32");
const backend = join(root, "apps/dashboard/backend");
const cache = join(root, "dist-release/cache");
const out = join(root, "dist-release/runtime");

const run = (command, args, options = {}) => execFileSync(command, args, { stdio: "inherit", cwd: root, ...options });
// npm is a .cmd file on Windows, which only a shell can start. No argument comes from outside.
const npm = (args) => run("npm", args, { cwd: backend, shell: process.platform === "win32" });

async function download() {
  const file = join(cache, `${NODE}-${spec.archive.replaceAll("/", "-")}`);
  const valid = () => createHash("sha256").update(readFileSync(file)).digest("hex") === spec.sha256;
  if (existsSync(file) && valid()) return file;
  mkdirSync(cache, { recursive: true });
  const response = await fetch(`https://nodejs.org/dist/${NODE}/${spec.archive}`);
  if (!response.ok) throw new Error(`Node indirilemedi: HTTP ${response.status}`);
  writeFileSync(file, Buffer.from(await response.arrayBuffer()));
  if (!valid()) { rmSync(file); throw new Error("Node arşivinin SHA-256 değeri uyuşmuyor"); }
  return file;
}

// Named amadeus-node: bundled.rs tells its own leftovers from somebody else's Node by it.
function addNode(archive) {
  if (windows) { cpSync(archive, join(out, "amadeus-node.exe")); return; }
  const inside = `node-${NODE}-${target}`;
  run("tar", ["-xzf", archive, "-C", out, `${inside}/bin/node`, `${inside}/LICENSE`]);
  renameSync(join(out, inside, "bin/node"), join(out, "amadeus-node"));
  renameSync(join(out, inside, "LICENSE"), join(out, "node-LICENSE"));
  rmSync(join(out, inside), { recursive: true });
}

async function addBackend() {
  const at = join(out, "backend");
  npm(["run", "build"]);
  mkdirSync(at);
  for (const name of ["dist", "drizzle", "package.json", "package-lock.json"]) cpSync(join(backend, name), join(at, name), { recursive: true });
  // The lock file decides the versions. No install script runs: the only native
  // module, better-sqlite3, brings its binaries along.
  run("npm", ["ci", "--omit=dev", "--ignore-scripts", "--no-audit", "--no-fund"], { cwd: at, shell: process.platform === "win32" });
  const sqlite = join(at, "node_modules/better-sqlite3");
  for (const name of readdirSync(join(sqlite, "prebuilds"))) if (name !== `${target}.node`) rmSync(join(sqlite, "prebuilds", name));
  for (const name of ["deps", "src", "build"]) rmSync(join(sqlite, name), { recursive: true, force: true });
  rmSync(join(at, "dist/tsconfig.tsbuildinfo"), { force: true });
  await bundleBackend(at, backend);
  const files = (dir) => readdirSync(dir, { recursive: true }).map((name) => join(dir, name));
  for (const file of files(at)) if (/\.(d\.[cm]?ts|map)$/.test(file)) rmSync(file, { force: true });
}

function addGateway() {
  const [GOOS, GOARCH] = spec.go;
  run("go", ["build", "-trimpath", "-ldflags=-s -w", "-o", join(out, windows ? "amadeus-gateway.exe" : "amadeus-gateway"), "./apps/gateway/cmd/gateway"],
    { env: { ...process.env, GOOS, GOARCH, CGO_ENABLED: "0" } });
}

function sign() {
  const identity = process.env.APPLE_SIGNING_IDENTITY || "-";
  // Apple's time stamp needs a real identity.
  const common = ["--force", "--options", "runtime", "--sign", identity, ...(identity === "-" ? [] : ["--timestamp"])];
  const native = join(out, `backend/node_modules/better-sqlite3/prebuilds/${target}.node`);
  run("codesign", [...common, native]);
  run("codesign", [...common, join(out, "amadeus-gateway")]);
  run("codesign", [...common, "--entitlements", join(here, "node-entitlements.plist"), join(out, "amadeus-node")]);
}

rmSync(out, { recursive: true, force: true });
mkdirSync(out, { recursive: true });
addNode(await download());
await addBackend();
addGateway();
if (!windows) {
  chmodSync(join(out, "amadeus-node"), 0o755);
  sign();
}
console.log(`Hazır: ${out} (${target})`);
