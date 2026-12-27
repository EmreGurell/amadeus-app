import { BadRequestException } from '@nestjs/common';

// McpPolicy is the OA-02 phase 3 data contract for a type=mcp skill's
// server/tool access rules (design doc section 5.1). It carries no
// credentials - Connection stays the only auth-bearing field on a skill -
// so unlike connection this never goes through SkillSecretsService
// redact/resolve.
//
// A null/absent policy on a skill means "every tool is unknown effect,
// prompt approval" - that default lives in the Gate classifier (OA-02
// phase 6), not here; this module only validates a policy that IS present.
export type McpEffect = 'read' | 'write' | 'execute' | 'unknown';
export type McpApproval = 'auto' | 'prompt' | 'deny';
export type McpGrantScope = 'exact_call';

export interface McpToolPolicy {
  effect: McpEffect;
  approval: McpApproval;
  grant_scope?: McpGrantScope;
}

export interface McpServerPolicy {
  default: McpToolPolicy;
  tools?: Record<string, McpToolPolicy>;
}

export interface McpPolicy {
  version: 1;
  revision: string;
  servers: Record<string, McpServerPolicy>;
}

const EFFECTS: McpEffect[] = ['read', 'write', 'execute', 'unknown'];
const APPROVALS: McpApproval[] = ['auto', 'prompt', 'deny'];
const GRANT_SCOPES: McpGrantScope[] = ['exact_call'];
const TOOL_POLICY_KEYS = ['effect', 'approval', 'grant_scope'];

function fail(detail: string): never {
  throw new BadRequestException(`mcp_policy: ${detail}`);
}

function assertNoUnknownKeys(
  value: Record<string, unknown>,
  allowed: string[],
  where: string,
): void {
  for (const key of Object.keys(value)) {
    if (!allowed.includes(key)) fail(`${where}: bilinmeyen alan "${key}"`);
  }
}

// parseToolPolicy validates one {effect, approval, grant_scope?} entry.
// isDefault distinguishes a server's blanket "default" entry (which the
// design forbids from being an auto-approved read-all wildcard) from a
// tool-specific entry (where an explicit read+auto rule is exactly the
// allowed case).
function parseToolPolicy(
  raw: unknown,
  where: string,
  isDefault: boolean,
): McpToolPolicy {
  if (typeof raw !== 'object' || raw === null || Array.isArray(raw)) {
    fail(`${where}: nesne olmalı`);
  }
  const value = raw as Record<string, unknown>;
  assertNoUnknownKeys(value, TOOL_POLICY_KEYS, where);
  if (!EFFECTS.includes(value.effect as McpEffect)) {
    fail(`${where}.effect: ${EFFECTS.join('|')} olmalı`);
  }
  if (!APPROVALS.includes(value.approval as McpApproval)) {
    fail(`${where}.approval: ${APPROVALS.join('|')} olmalı`);
  }
  const effect = value.effect as McpEffect;
  const approval = value.approval as McpApproval;
  // "auto yalnız açık read kuralında kullanılmalı" - and a server's default
  // entry is never an explicit per-tool read rule, so default+auto is
  // rejected even when effect=read (no server-level read/auto wildcard).
  if (approval === 'auto' && (effect !== 'read' || isDefault)) {
    fail(
      `${where}: approval=auto yalnız açık, tool-özel effect=read kuralında kullanılabilir`,
    );
  }
  const policy: McpToolPolicy = { effect, approval };
  if (value.grant_scope !== undefined) {
    if (!GRANT_SCOPES.includes(value.grant_scope as McpGrantScope)) {
      fail(`${where}.grant_scope: ${GRANT_SCOPES.join('|')} olmalı`);
    }
    policy.grant_scope = value.grant_scope as McpGrantScope;
  }
  return policy;
}

function parseServerPolicy(raw: unknown, where: string): McpServerPolicy {
  if (typeof raw !== 'object' || raw === null || Array.isArray(raw)) {
    fail(`${where}: nesne olmalı`);
  }
  const value = raw as Record<string, unknown>;
  assertNoUnknownKeys(value, ['default', 'tools'], where);
  if (value.default === undefined) fail(`${where}.default zorunlu`);
  const server: McpServerPolicy = {
    default: parseToolPolicy(value.default, `${where}.default`, true),
  };
  if (value.tools !== undefined) {
    if (
      typeof value.tools !== 'object' ||
      value.tools === null ||
      Array.isArray(value.tools)
    ) {
      fail(`${where}.tools: nesne olmalı`);
    }
    const tools: Record<string, McpToolPolicy> = {};
    for (const [toolName, toolRaw] of Object.entries(
      value.tools as Record<string, unknown>,
    )) {
      if (toolName.trim() === '') fail(`${where}.tools: boş tool adı`);
      tools[toolName] = parseToolPolicy(
        toolRaw,
        `${where}.tools.${toolName}`,
        false,
      );
    }
    server.tools = tools;
  }
  return server;
}

// parseMcpPolicy validates an incoming mcp_policy value end to end. Throws
// BadRequestException on any structural or enum violation - there is no
// partial/best-effort acceptance, matching connection's existing
// all-or-nothing validation in SkillsService.
export function parseMcpPolicy(raw: unknown): McpPolicy {
  if (typeof raw !== 'object' || raw === null || Array.isArray(raw)) {
    fail('nesne olmalı');
  }
  const value = raw as Record<string, unknown>;
  assertNoUnknownKeys(value, ['version', 'revision', 'servers'], 'mcp_policy');
  if (value.version !== 1) fail('version yalnız 1 olabilir');
  if (typeof value.revision !== 'string' || value.revision.trim() === '') {
    fail('revision boş olamaz');
  }
  if (
    typeof value.servers !== 'object' ||
    value.servers === null ||
    Array.isArray(value.servers)
  ) {
    fail('servers nesne olmalı');
  }
  const serverEntries = Object.entries(
    value.servers as Record<string, unknown>,
  );
  if (serverEntries.length === 0) fail('servers en az bir kayıt içermeli');
  const servers: Record<string, McpServerPolicy> = {};
  for (const [serverId, serverRaw] of serverEntries) {
    if (serverId.trim() === '') fail('servers: boş server id');
    servers[serverId] = parseServerPolicy(
      serverRaw,
      `mcp_policy.servers.${serverId}`,
    );
  }
  return { version: 1, revision: value.revision, servers };
}
