import type { TranscriptItem } from "./transcript.ts";

// RequestPluginInstall (H8.2-4): the model proposes a plugin source; the person decides. Live, the gateway raises
// it as an approval_request with kind "plugin_install" whose input is {source, reason}, or (H8.2-5b, a plugin picked
// from a registered list) {marketplace_id, plugin, marketplace, marketplace_source, reason}, the list's name and
// address read by the gateway from the backend; it is answered at
// POST /v1/harness/approvals/{id}/answer with {installed: {plugin_id}} or {dismissed: true}. Saved, it is the tool
// item: the input is the request, the output the result the model got.

export const PLUGIN_INSTALL_TOOL = "RequestPluginInstall";

const isRecord = (value: unknown): value is Record<string, unknown> =>
  typeof value === "object" && value !== null && !Array.isArray(value);

/**
 * Whether a tool name is the gateway's own RequestPluginInstall, bare or as the bridge's mcp__amadeus__ alias. Exact:
 * another MCP server's tool of the same name must not be drawn as this card.
 */
export function isPluginInstallTool(tool: string | undefined): boolean {
  return tool === PLUGIN_INSTALL_TOOL || tool === `mcp__amadeus__${PLUGIN_INSTALL_TOOL}`;
}

/** Whether an item is the live install request card. */
export function isPluginInstallApproval(item: TranscriptItem): boolean {
  return item.kind === "approval" && Boolean(item.approvalId) && isPluginInstallTool(item.tool);
}

/** The entry of a registered list a request names. `marketplace` and `marketplaceSource` are "" when unknown (a saved request holds only the model's own words). */
export interface PluginListedRequest { marketplaceId: string; plugin: string; marketplace: string; marketplaceSource: string }

/**
 * A request: a git address (`source`, `listed` null) or an entry of a list (`listed`; `source` is then the list's own
 * address, "" when unknown, never the model's).
 */
export interface PluginInstallInput { source: string; reason: string; listed: PluginListedRequest | null }

const text = (value: unknown): string => typeof value === "string" ? value : "";

/** The request of a card's or a tool item's input; null when it is not usable (exactly one of the two forms). */
export function parsePluginInstallInput(input: unknown): PluginInstallInput | null {
  if (!isRecord(input) || typeof input.reason !== "string") return null;
  const hasSource = typeof input.source === "string" && input.source.trim() !== "";
  const hasListed = input.marketplace_id !== undefined || input.plugin !== undefined;
  if (hasSource === hasListed) return null;
  if (hasSource) return { source: input.source as string, reason: input.reason, listed: null };
  if (typeof input.marketplace_id !== "string" || !input.marketplace_id.trim() || typeof input.plugin !== "string" || !input.plugin.trim()) return null;
  return {
    source: text(input.marketplace_source), reason: input.reason,
    listed: { marketplaceId: input.marketplace_id, plugin: input.plugin, marketplace: text(input.marketplace), marketplaceSource: text(input.marketplace_source) },
  };
}

/** The host of an https source, "" when it has none. */
export function sourceHost(source: string): string {
  try { return new URL(source.split("#")[0]!).host; } catch { return ""; }
}

/** The answer endpoint's body: exactly {installed: {plugin_id}} or {dismissed: true}. */
export function pluginInstallAnswerBody(answer: { pluginId: string } | "dismiss"): { installed: { plugin_id: string } } | { dismissed: true } {
  return answer === "dismiss" ? { dismissed: true } : { installed: { plugin_id: answer.pluginId } };
}

export type PluginInstallOutcome =
  | { status: "installed"; name: string; skills: string[]; commands: string[]; assignedToThisAgent: boolean; note: string }
  | { status: "declined"; note: string }
  | { status: "already_installed"; name: string; active: boolean; note: string };

const strings = (value: unknown): string[] => Array.isArray(value) ? value.filter((entry): entry is string => typeof entry === "string") : [];

/** What a finished tool item's output says; null for an error or another shape. */
export function parsePluginInstallResult(output: string | undefined, isError?: boolean): PluginInstallOutcome | null {
  if (!output || isError) return null;
  let parsed: unknown;
  try { parsed = JSON.parse(output); } catch { return null; }
  if (!isRecord(parsed)) return null;
  const note = typeof parsed.note === "string" ? parsed.note : "";
  const name = typeof parsed.name === "string" ? parsed.name : "";
  if (parsed.status === "installed") {
    return { status: "installed", name, skills: strings(parsed.skills), commands: strings(parsed.commands),
      assignedToThisAgent: parsed.assigned_to_this_agent === true, note };
  }
  if (parsed.status === "declined") return { status: "declined", note };
  if (parsed.status === "already_installed") return { status: "already_installed", name, active: parsed.active !== false, note };
  return null;
}

/** The request and its result a finished request shows, from the card (live) or the saved tool item. */
export function pluginInstallSummary(item: TranscriptItem): (PluginInstallInput & { outcome: PluginInstallOutcome | null }) | null {
  const request = parsePluginInstallInput(item.input);
  if (!request) return null;
  if (item.kind === "approval") {
    if (item.decision === "dismissed") return { ...request, outcome: { status: "declined", note: "" } };
    if (item.decision === "installed") {
      return { ...request, outcome: { status: "installed", name: "", skills: [], commands: [], assignedToThisAgent: false, note: "" } };
    }
    return { ...request, outcome: null };
  }
  return { ...request, outcome: parsePluginInstallResult(item.output, item.isError) };
}
