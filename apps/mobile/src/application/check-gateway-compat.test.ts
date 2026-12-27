import assert from 'node:assert/strict';
import test from 'node:test';
import { checkGatewayCompat } from './check-gateway-compat.ts';
import { fetchGatewayMeta } from '../data/http-gateway-meta-repository.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 'tok', sessionId: 's' };
const wire = (over: object = {}) => ({ api_version: 1, min_client_api: 1, capabilities: ['chat.stream', 'attachments', 'vault.search', 'harness'], gateway_version: 'abc', ...over });
const fetcherOf = (respond: () => Response) => (async () => respond()) as unknown as typeof fetch;

test('compatible gateway is ok and the request goes through the device proxy path', async () => {
  const urls: string[] = [];
  const check = await checkGatewayCompat(() => fetchGatewayMeta(config, (async (url: string) => { urls.push(url); return Response.json(wire()); }) as unknown as typeof fetch));
  assert.equal(urls[0], 'https://example.test/gateway/v1/meta');
  assert.deepEqual(check.status === 'reachable' && check.compat, { level: 'ok' });
});

test('min_client_api above the app blocks; missing required blocks; missing optional warns', async () => {
  const run = (body: object) => checkGatewayCompat(() => fetchGatewayMeta(config, fetcherOf(() => Response.json(wire(body)))));
  const blocked = await run({ min_client_api: 99 });
  assert.equal(blocked.status === 'reachable' && blocked.compat.level, 'block');
  const noChat = await run({ capabilities: ['attachments'] });
  assert.equal(noChat.status === 'reachable' && noChat.compat.level, 'block');
  const noVault = await run({ capabilities: ['chat.stream'] });
  assert.equal(noVault.status === 'reachable' && noVault.compat.level, 'warn');
});

test('old gateway (404) is unknown: warn, never block; network failure is unreachable', async () => {
  const old = await checkGatewayCompat(() => fetchGatewayMeta(config, fetcherOf(() => Response.json({ message: 'Not Found' }, { status: 404 }))));
  assert.deepEqual(old.status === 'reachable' && old.compat, { level: 'warn', reason: 'unknown', missing: [] });
  const bad = await checkGatewayCompat(() => fetchGatewayMeta(config, fetcherOf(() => Response.json({ nope: true }))));
  assert.equal(bad.status === 'reachable' && bad.compat.level, 'warn');
  const down = await checkGatewayCompat(() => fetchGatewayMeta(config, fetcherOf(() => Response.json({}, { status: 502 }))));
  assert.equal(down.status, 'unreachable');
});
