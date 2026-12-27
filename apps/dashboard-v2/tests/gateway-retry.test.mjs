import assert from "node:assert/strict";
import test from "node:test";
import { retryGatewayRequest } from "../src/lib/gateway-retry.mjs";

test("a network failure enters waiting and retries until the request succeeds", async () => {
  let calls = 0;
  const waiting = [];
  const result = await retryGatewayRequest(async () => {
    calls += 1;
    if (calls === 1) throw Object.assign(new Error("Gateway unavailable"), { status: 0 });
    return "ready";
  }, {
    onGatewayReady: async () => () => {},
    onWaiting: (error) => waiting.push(error),
    retryDelaysMs: [0],
  });

  assert.equal(result, "ready");
  assert.equal(calls, 2);
  assert.equal(waiting.length, 1);
});

test("a gateway 5xx response is treated as temporary", async () => {
  let calls = 0;
  const result = await retryGatewayRequest(async () => {
    calls += 1;
    if (calls === 1) throw Object.assign(new Error("Gateway error"), { status: 502 });
    return "ready";
  }, { retryDelaysMs: [0] });

  assert.equal(result, "ready");
  assert.equal(calls, 2);
});

test("a gateway 4xx response is returned as a permanent error", async () => {
  const error = Object.assign(new Error("Target is invalid"), { status: 404 });
  let calls = 0;

  await assert.rejects(retryGatewayRequest(async () => {
    calls += 1;
    throw error;
  }, {
    onGatewayReady: async () => () => {},
    retryDelaysMs: [0],
  }), (received) => received === error);
  assert.equal(calls, 1);
});

test("the gateway-ready event wakes a pending retry immediately", async () => {
  let calls = 0;
  let signalReady;
  const resultPromise = retryGatewayRequest(async () => {
    calls += 1;
    if (calls === 1) throw Object.assign(new Error("Gateway unavailable"), { status: 0 });
    return "ready";
  }, {
    onGatewayReady: async (callback) => {
      signalReady = callback;
      return () => {};
    },
    retryDelaysMs: [60_000],
  });

  await new Promise((resolve) => setTimeout(resolve, 0));
  signalReady();
  assert.equal(await resultPromise, "ready");
  assert.equal(calls, 2);
});

test("a request-specific retry policy can reject status-zero errors", async () => {
  const error = Object.assign(new Error("Local invoke failure"), { status: 0 });
  let calls = 0;

  await assert.rejects(retryGatewayRequest(async () => {
    calls += 1;
    throw error;
  }, {
    shouldRetry: () => false,
    retryDelaysMs: [0],
  }), (received) => received === error);
  assert.equal(calls, 1);
});

test("aborting while waiting for a retry removes the gateway-ready listener", async () => {
  const controller = new AbortController();
  let notifyWaiting;
  const waiting = new Promise((resolve) => { notifyWaiting = resolve; });
  let calls = 0;
  let unlistenCalls = 0;
  const request = retryGatewayRequest(async () => {
    calls += 1;
    throw Object.assign(new Error("Gateway unavailable"), { status: 0 });
  }, {
    onGatewayReady: async () => () => { unlistenCalls += 1; },
    onWaiting: notifyWaiting,
    retryDelaysMs: [60_000],
    signal: controller.signal,
  });

  await waiting;
  controller.abort(new Error("Cancelled"));
  await assert.rejects(request, /Cancelled/);
  assert.equal(calls, 1);
  assert.equal(unlistenCalls, 1);
});
