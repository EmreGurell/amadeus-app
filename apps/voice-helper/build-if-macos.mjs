import { spawnSync } from "node:child_process";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { platform } from "node:os";

if (platform() === "darwin") {
  const directory = dirname(fileURLToPath(import.meta.url));
  const optionalWhisper = process.argv.includes("--optional-whisper");
  const scripts = ["build.sh"];
  if (process.argv.includes("--with-whisper")) scripts.push("build-whisper.sh");
  for (const script of scripts) {
    const whisperCanBeSkipped = script === "build-whisper.sh" && optionalWhisper;
    const result = spawnSync(resolve(directory, script), [], {
      cwd: directory,
      stdio: "inherit",
    });
    if (whisperCanBeSkipped && (result.error || result.status !== 0)) {
      console.warn(
        "Uyarı: Whisper aracı derlenemedi; bu geliştirme oturumunda dikte Apple ile çalışacak.",
      );
      continue;
    }
    if (result.error) throw result.error;
    if (result.status !== 0) {
      throw new Error(`${script} failed with exit status ${result.status ?? "unknown"}`);
    }
  }
  // Outside build-whisper.sh, which skips a tool that is already built.
  const identity = process.env.AMADEUS_HELPER_IDENTITY;
  if (identity && scripts.includes("build-whisper.sh")) {
    const signed = spawnSync("codesign", ["--force", "--options", "runtime", "--timestamp", "--sign", identity, resolve(directory, "build/whisper-cli")], { stdio: "inherit" });
    if (signed.status !== 0) throw new Error("whisper-cli could not be signed");
  }
}
