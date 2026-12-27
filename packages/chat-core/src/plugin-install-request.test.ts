import assert from "node:assert/strict";
import test from "node:test";
import {
  isPluginInstallApproval, isPluginInstallTool, parsePluginInstallInput, parsePluginInstallResult, pluginInstallAnswerBody,
  pluginInstallSummary, sourceHost,
} from "./plugin-install-request.ts";
import { emptyTranscript, fromWire, toWire, transcriptReducer, type StreamEvent, type TranscriptState } from "./transcript.ts";

const event = (state: TranscriptState, id: string, e: StreamEvent) => transcriptReducer(state, { type: "event", id, event: e });
const input = { source: "https://github.com/acme/tools.git#main:plugins/x", reason: "PDF doldurma için gerekli" };
const asked: StreamEvent = {
  type: "approval_request", approval_id: "ap-p", tool: "RequestPluginInstall", kind: "plugin_install", call_id: "toolu_p",
  input, once_only: true, summary: "Eklenti kurulum isteği",
};

test("tool names, with or without the bridge alias", () => {
  assert.equal(isPluginInstallTool("RequestPluginInstall"), true);
  assert.equal(isPluginInstallTool("mcp__amadeus__RequestPluginInstall"), true);
  assert.equal(isPluginInstallTool("AskUserQuestion"), false);
  // Another MCP server's tool of the same name is not the gateway's card.
  assert.equal(isPluginInstallTool("mcp__other__RequestPluginInstall"), false);
  assert.equal(isPluginInstallTool("mcp__x__amadeus__RequestPluginInstall"), false);
  assert.equal(isPluginInstallTool(undefined), false);
});

test("input parsing keeps only a usable source and reason", () => {
  assert.deepEqual(parsePluginInstallInput(input), { ...input, listed: null });
  assert.equal(parsePluginInstallInput({ source: "", reason: "x" }), null);
  assert.equal(parsePluginInstallInput({ source: "https://a/b" }), null);
  assert.equal(parsePluginInstallInput(null), null);
});

test("host of the source", () => {
  assert.equal(sourceHost(input.source), "github.com");
  assert.equal(sourceHost("nonsense"), "");
});

test("answer bodies are exactly the two shapes", () => {
  assert.deepEqual(pluginInstallAnswerBody({ pluginId: "p1" }), { installed: { plugin_id: "p1" } });
  assert.deepEqual(pluginInstallAnswerBody("dismiss"), { dismissed: true });
});

test("a request event becomes one card, even delivered twice; decisions close it", () => {
  let state = event(emptyTranscript, "t:1", { type: "tool_use", tool: "mcp__amadeus__RequestPluginInstall", call_id: "toolu_p", input });
  state = event(state, "t:2", asked);
  state = event(state, "t:3", asked);
  assert.equal(state.items.filter((item) => item.kind === "approval").length, 1);
  const card = state.items[1]!;
  assert.equal(isPluginInstallApproval(card), true);
  assert.equal(isPluginInstallApproval(state.items[0]!), false);
  assert.deepEqual(pluginInstallSummary(card), { ...input, listed: null, outcome: null });
  state = event(state, "t:4", { type: "approval.decided", approval_id: "ap-p", decision: "installed" });
  assert.equal(state.items[1]!.decision, "installed");
  assert.equal(pluginInstallSummary(state.items[1]!)?.outcome?.status, "installed");
});

test("dismissed closes the card", () => {
  let state = event(emptyTranscript, "t:1", asked);
  state = event(state, "t:2", { type: "approval.decided", approval_id: "ap-p", decision: "dismissed" });
  assert.equal(pluginInstallSummary(state.items[0]!)?.outcome?.status, "declined");
});

test("saved tool item reads as a read-only summary", () => {
  const out = JSON.stringify({ status: "installed", name: "pdf-tools", skills: ["a"], commands: ["b"], assigned_to_this_agent: true, note: "n" });
  let state = event(emptyTranscript, "t:1", { type: "tool_use", tool: "mcp__amadeus__RequestPluginInstall", call_id: "toolu_p", input });
  state = event(state, "t:2", { type: "tool_result", tool: "mcp__amadeus__RequestPluginInstall", call_id: "toolu_p", output: out });
  const saved = fromWire(JSON.parse(JSON.stringify(toWire(state.items))));
  const summary = pluginInstallSummary(saved[0]!)!;
  assert.equal(summary.source, input.source);
  assert.deepEqual(summary.outcome, { status: "installed", name: "pdf-tools", skills: ["a"], commands: ["b"], assignedToThisAgent: true, note: "n" });
});

test("results: declined, already installed, errors and junk", () => {
  assert.deepEqual(parsePluginInstallResult(JSON.stringify({ status: "declined", note: "x" })), { status: "declined", note: "x" });
  assert.deepEqual(parsePluginInstallResult(JSON.stringify({ status: "already_installed", name: "n", active: false, note: "" })),
    { status: "already_installed", name: "n", active: false, note: "" });
  // Not said (the gateway could not read it) is not "switched off".
  assert.deepEqual(parsePluginInstallResult(JSON.stringify({ status: "already_installed", name: "n", note: "" })),
    { status: "already_installed", name: "n", active: true, note: "" });
  assert.equal(parsePluginInstallResult("nope"), null);
  assert.equal(parsePluginInstallResult(JSON.stringify({ status: "installed" }), true), null);
  assert.equal(parsePluginInstallResult(JSON.stringify({ status: "weird" })), null);
});

const listedInput = { marketplace_id: "m1", plugin: "pdf-tools", marketplace: "Acme Listesi", marketplace_source: "https://github.com/acme/list.git#main", reason: "PDF için" };

test("a list request: exactly the two forms, the list's own name and address", () => {
  assert.deepEqual(parsePluginInstallInput(listedInput), {
    source: "https://github.com/acme/list.git#main", reason: "PDF için",
    listed: { marketplaceId: "m1", plugin: "pdf-tools", marketplace: "Acme Listesi", marketplaceSource: "https://github.com/acme/list.git#main" },
  });
  // A saved request holds only the model's words: no list name, no address.
  assert.deepEqual(parsePluginInstallInput({ marketplace_id: "m1", plugin: "pdf-tools", reason: "r" }), {
    source: "", reason: "r", listed: { marketplaceId: "m1", plugin: "pdf-tools", marketplace: "", marketplaceSource: "" },
  });
  for (const bad of [
    { ...listedInput, source: "https://a/b" }, { reason: "r" }, { marketplace_id: "m1", reason: "r" }, { plugin: "p", reason: "r" },
    { marketplace_id: "", plugin: "p", reason: "r" }, { marketplace_id: "m1", plugin: " ", reason: "r" }, { marketplace_id: "m1", plugin: "p" },
    { marketplace_id: 1, plugin: "p", reason: "r" },
  ]) assert.equal(parsePluginInstallInput(bad), null, JSON.stringify(bad));
});

test("a list request becomes a card and reads back from the saved tool item", () => {
  const request: StreamEvent = { ...asked, input: listedInput };
  let state = event(emptyTranscript, "t:1", request);
  assert.equal(isPluginInstallApproval(state.items[0]!), true);
  assert.equal(pluginInstallSummary(state.items[0]!)?.listed?.marketplace, "Acme Listesi");
  state = event(state, "t:2", { type: "approval.decided", approval_id: "ap-p", decision: "installed" });
  assert.equal(pluginInstallSummary(state.items[0]!)?.outcome?.status, "installed");

  const saved = { marketplace_id: "m1", plugin: "pdf-tools", reason: "r" };
  let tool = event(emptyTranscript, "t:1", { type: "tool_use", tool: "mcp__amadeus__RequestPluginInstall", call_id: "toolu_p", input: saved });
  tool = event(tool, "t:2", { type: "tool_result", tool: "mcp__amadeus__RequestPluginInstall", call_id: "toolu_p", output: JSON.stringify({ status: "already_installed", name: "pdf-tools", note: "" }) });
  const summary = pluginInstallSummary(fromWire(JSON.parse(JSON.stringify(toWire(tool.items))))[0]!)!;
  assert.equal(summary.listed?.plugin, "pdf-tools");
  assert.equal(summary.listed?.marketplace, "");
  assert.equal(summary.outcome?.status, "already_installed");
});
