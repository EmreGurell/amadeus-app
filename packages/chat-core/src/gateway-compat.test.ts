import assert from "node:assert/strict";
import test from "node:test";
import { CLIENT_API_VERSION, evaluateGatewayCompat, gatewayCompatMessage, gatewayHasCapability, parseGatewayMeta } from "./gateway-compat.ts";

const meta = (over: Partial<{ apiVersion: number; minClientApi: number; capabilities: string[] }> = {}) =>
  ({ apiVersion: 1, minClientApi: 1, capabilities: ["chat.stream", "attachments"], gatewayVersion: "abc", storageBlocked: false, ...over });

test("parseGatewayMeta maps the wire shape and rejects malformed bodies", () => {
  assert.deepEqual(
    parseGatewayMeta({ api_version: 2, min_client_api: 1, capabilities: ["a"], gateway_version: "x" }),
    { apiVersion: 2, minClientApi: 1, capabilities: ["a"], gatewayVersion: "x", storageBlocked: false },
  );
  assert.equal(parseGatewayMeta({ api_version: 2, min_client_api: 1, capabilities: [], storage_blocked: true })?.storageBlocked, true);
  assert.equal(parseGatewayMeta(null), null);
  assert.equal(parseGatewayMeta({ api_version: "1", min_client_api: 1, capabilities: [] }), null);
  assert.equal(parseGatewayMeta({ api_version: 1, min_client_api: 1, capabilities: [1] }), null);
});

test("compatible gateway is ok", () => {
  assert.deepEqual(evaluateGatewayCompat(meta(), { required: ["chat.stream"], optional: ["attachments"] }), { level: "ok" });
});

test("client older than min_client_api blocks", () => {
  const verdict = evaluateGatewayCompat(meta({ minClientApi: CLIENT_API_VERSION + 1 }));
  assert.equal(verdict.level, "block");
  assert.match(gatewayCompatMessage(verdict) ?? "", /uyumsuz.*güncelleyin/);
});

test("missing required capability blocks, missing optional only warns", () => {
  assert.deepEqual(evaluateGatewayCompat(meta(), { required: ["rooms"] }), { level: "block", reason: "required_missing", missing: ["rooms"] });
  assert.deepEqual(evaluateGatewayCompat(meta(), { optional: ["vault.search"] }), { level: "warn", reason: "optional_missing", missing: ["vault.search"] });
});

test("unknown meta (old gateway 404) warns and never blocks", () => {
  const verdict = evaluateGatewayCompat(null, { required: ["chat.stream"] });
  assert.deepEqual(verdict, { level: "warn", reason: "unknown", missing: [] });
  assert.equal(gatewayHasCapability(null, "anything"), true);
  assert.equal(gatewayHasCapability(meta(), "rooms"), false);
  assert.equal(gatewayCompatMessage({ level: "ok" }), null);
});
