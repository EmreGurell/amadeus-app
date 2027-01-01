import { apiJson } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

// One line of the bots' long-term memory; id is the project's or the bot's.
export interface LongMemoryLine {
  layer: "shared" | "project" | "agent";
  id: string;
  name: string;
  text: string;
}

interface MemoryFilesBody {
  files?: { layer: LongMemoryLine["layer"]; id?: string; name?: string; file: string; text: string }[];
}

const PATH = "/v1/harness/memory";

// Newest first within each memory; headings and empty lines are not entries.
export function longMemoryLines(body: MemoryFilesBody): LongMemoryLine[] {
  return (body.files ?? []).filter((file) => file.file === "ARCHIVE").flatMap((file) => file.text.split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "" && !line.startsWith("#"))
    .reverse()
    .map((text) => ({ layer: file.layer, id: file.id ?? "", name: file.name ?? "", text })));
}

export async function fetchLongMemory(): Promise<LongMemoryLine[]> {
  return longMemoryLines(await apiJson<MemoryFilesBody>("gateway", "GET", PATH));
}

export async function forgetLongMemory({ layer, id, text }: LongMemoryLine): Promise<LongMemoryLine[]> {
  return longMemoryLines(await apiJson<MemoryFilesBody>("gateway", "POST", `${PATH}/forget`, { layer, id, text }));
}

export function longMemoryOwner(line: LongMemoryLine): string {
  if (line.layer === "shared") return t("Bütün botlar");
  if (line.layer === "project") return t("Proje belleği");
  return line.name || t("Bot belleği");
}
