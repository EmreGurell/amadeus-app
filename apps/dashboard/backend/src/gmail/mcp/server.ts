import { GmailClient } from './gmail-client';
import { callTool, TOOLS } from './tools';

const SUPPORTED_PROTOCOLS = ['2025-06-18', '2025-03-26', '2024-11-05'];
const SERVER_INFO = { name: 'amadeus-gmail', version: '1.0.0' };

type Id = string | number | null;
type Response = { jsonrpc: '2.0'; id: Id; result?: unknown; error?: { code: number; message: string } };

const failure = (id: Id, code: number, message: string): Response => ({ jsonrpc: '2.0', id, error: { code, message } });

// handleLine maps one input line to at most one output line (null for
// notifications). Pure with respect to stdio so tests can call it directly.
export async function handleLine(line: string, client: GmailClient): Promise<string | null> {
  let message: unknown;
  try {
    message = JSON.parse(line);
  } catch {
    return JSON.stringify(failure(null, -32700, 'Parse error'));
  }
  if (typeof message !== 'object' || message === null || Array.isArray(message)) {
    return JSON.stringify(failure(null, -32600, 'Invalid Request'));
  }
  const request = message as { jsonrpc?: unknown; id?: unknown; method?: unknown; params?: unknown };
  const hasId = request.id !== undefined;
  const id: Id = typeof request.id === 'string' || typeof request.id === 'number' ? request.id : null;
  if (request.jsonrpc !== '2.0' || typeof request.method !== 'string' || (hasId && id === null)) {
    return JSON.stringify(failure(id, -32600, 'Invalid Request'));
  }
  const params = (typeof request.params === 'object' && request.params !== null ? request.params : {}) as Record<string, unknown>;

  if (!hasId) return null; // notifications (notifications/initialized, ...) get no reply

  switch (request.method) {
    case 'initialize': {
      const wanted = typeof params.protocolVersion === 'string' ? params.protocolVersion : '';
      const protocolVersion = SUPPORTED_PROTOCOLS.includes(wanted) ? wanted : SUPPORTED_PROTOCOLS[0];
      return JSON.stringify({
        jsonrpc: '2.0',
        id,
        result: { protocolVersion, capabilities: { tools: {} }, serverInfo: SERVER_INFO },
      });
    }
    case 'ping':
      return JSON.stringify({ jsonrpc: '2.0', id, result: {} });
    case 'tools/list':
      return JSON.stringify({
        jsonrpc: '2.0',
        id,
        result: {
          tools: TOOLS.map(({ name, description, inputSchema, annotations }) => ({ name, description, inputSchema, annotations })),
        },
      });
    case 'tools/call': {
      if (typeof params.name !== 'string') return JSON.stringify(failure(id, -32602, 'Invalid params: name'));
      const result = await callTool(client, params.name, params.arguments);
      if (!result) return JSON.stringify(failure(id, -32602, `Unknown tool: ${params.name}`));
      return JSON.stringify({ jsonrpc: '2.0', id, result });
    }
    default:
      return JSON.stringify(failure(id, -32601, 'Method not found'));
  }
}
