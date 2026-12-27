// The file an installed app reads to learn of a newer version.
//
//   node scripts/release/latest.mjs manifest <owner/name> <tag> <folder with the packages> <notes file> <out>
//   node scripts/release/latest.mjs newer <latest.json> <latest.json that is published now>
//
// `newer` ends with 0 when the first is the newer version, and with 10 when it is not:
// the beta channel only moves forward.
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { basename, join } from "node:path";
import { fileURLToPath } from "node:url";
import { compare, parseTag } from "./version.mjs";

const PLATFORMS = {
  "darwin-aarch64": /_aarch64\.app\.tar\.gz$/,
  "darwin-x86_64": /_x64\.app\.tar\.gz$/,
  "windows-x86_64": /_x64-setup\.exe$/,
};

export function manifest(repo, tag, folder, notes, now = new Date()) {
  if (!/^[\w.-]+\/[\w.-]+$/.test(repo)) throw new Error(`Depo adı geçersiz: ${repo}`);
  const { version } = parseTag(tag);
  const files = readdirSync(folder);
  const platforms = {};
  for (const [platform, pattern] of Object.entries(PLATFORMS)) {
    const found = files.filter((name) => pattern.test(name));
    if (found.length !== 1) throw new Error(`${platform}: 1 paket beklenirken ${found.length} bulundu`);
    // Without its signature the app would refuse the package.
    const signature = readFileSync(join(folder, `${found[0]}.sig`), "utf8").trim();
    if (!signature) throw new Error(`${found[0]}: imza boş`);
    platforms[platform] = { signature, url: `https://github.com/${repo}/releases/download/${tag}/${encodeURIComponent(basename(found[0]))}` };
  }
  return { version, notes: notes.trim(), pub_date: now.toISOString(), platforms };
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const [action, ...args] = process.argv.slice(2);
  if (action === "manifest" && args.length === 5) {
    const [repo, tag, folder, notes, out] = args;
    writeFileSync(out, `${JSON.stringify(manifest(repo, tag, folder, readFileSync(notes, "utf8")), null, 2)}\n`);
  } else if (action === "newer" && args.length === 2) {
    const [next, current] = args.map((file) => JSON.parse(readFileSync(file, "utf8")).version);
    process.exitCode = compare(next, current) > 0 ? 0 : 10;
  } else {
    throw new Error("Kullanım: latest.mjs manifest <depo> <etiket> <klasör> <notlar> <çıktı> | newer <yeni> <şimdiki>");
  }
}
