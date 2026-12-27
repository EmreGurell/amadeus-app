import { BadRequestException } from '@nestjs/common';
import { parseMcpPolicy } from './mcp-policy';

describe('parseMcpPolicy', () => {
  const base = {
    version: 1,
    revision: 'r1',
    servers: {
      github: {
        default: { effect: 'unknown', approval: 'prompt' },
      },
    },
  };

  it('accepts a minimal valid policy', () => {
    expect(parseMcpPolicy(base)).toEqual(base);
  });

  it('accepts an explicit tool-level read+auto rule', () => {
    const policy = {
      ...base,
      servers: {
        github: {
          default: { effect: 'unknown', approval: 'prompt' },
          tools: { get_file_contents: { effect: 'read', approval: 'auto' } },
        },
      },
    };
    expect(parseMcpPolicy(policy)).toEqual(policy);
  });

  it('accepts grant_scope=exact_call on an execute tool', () => {
    const policy = {
      ...base,
      servers: {
        penpot: {
          default: { effect: 'unknown', approval: 'prompt' },
          tools: {
            execute_code: {
              effect: 'execute',
              approval: 'prompt',
              grant_scope: 'exact_call',
            },
          },
        },
      },
    };
    expect(parseMcpPolicy(policy)).toEqual(policy);
  });

  it.each([null, undefined, 'x', 42, [], true])(
    'rejects a non-object root %p',
    (v) => {
      expect(() => parseMcpPolicy(v)).toThrow(BadRequestException);
    },
  );

  it('rejects an unknown top-level field', () => {
    expect(() => parseMcpPolicy({ ...base, extra: 1 })).toThrow(
      BadRequestException,
    );
  });

  it('rejects version other than 1', () => {
    expect(() => parseMcpPolicy({ ...base, version: 2 })).toThrow(
      BadRequestException,
    );
  });

  it('rejects a missing/empty revision', () => {
    expect(() => parseMcpPolicy({ ...base, revision: '' })).toThrow(
      BadRequestException,
    );
    expect(() =>
      parseMcpPolicy({ version: base.version, servers: base.servers }),
    ).toThrow(BadRequestException);
  });

  it('rejects empty servers', () => {
    expect(() => parseMcpPolicy({ ...base, servers: {} })).toThrow(
      BadRequestException,
    );
  });

  it('rejects a server missing default', () => {
    expect(() =>
      parseMcpPolicy({ ...base, servers: { github: { tools: {} } } }),
    ).toThrow(BadRequestException);
  });

  it('rejects an unknown field inside a server entry', () => {
    expect(() =>
      parseMcpPolicy({
        ...base,
        servers: { github: { default: base.servers.github.default, extra: 1 } },
      }),
    ).toThrow(BadRequestException);
  });

  it('rejects an unknown effect value', () => {
    expect(() =>
      parseMcpPolicy({
        ...base,
        servers: {
          github: { default: { effect: 'delete', approval: 'prompt' } },
        },
      }),
    ).toThrow(BadRequestException);
  });

  it('rejects an unknown approval value', () => {
    expect(() =>
      parseMcpPolicy({
        ...base,
        servers: { github: { default: { effect: 'read', approval: 'allow' } } },
      }),
    ).toThrow(BadRequestException);
  });

  it('rejects a server default of effect=read + approval=auto (no read-all wildcard)', () => {
    expect(() =>
      parseMcpPolicy({
        ...base,
        servers: { github: { default: { effect: 'read', approval: 'auto' } } },
      }),
    ).toThrow(BadRequestException);
  });

  it('rejects approval=auto on a write tool', () => {
    expect(() =>
      parseMcpPolicy({
        ...base,
        servers: {
          github: {
            default: base.servers.github.default,
            tools: { push_files: { effect: 'write', approval: 'auto' } },
          },
        },
      }),
    ).toThrow(BadRequestException);
  });

  it('rejects approval=auto on an execute tool', () => {
    expect(() =>
      parseMcpPolicy({
        ...base,
        servers: {
          penpot: {
            default: base.servers.github.default,
            tools: { execute_code: { effect: 'execute', approval: 'auto' } },
          },
        },
      }),
    ).toThrow(BadRequestException);
  });

  it('rejects approval=auto on an unknown-effect tool', () => {
    expect(() =>
      parseMcpPolicy({
        ...base,
        servers: {
          github: {
            default: base.servers.github.default,
            tools: { mystery_tool: { effect: 'unknown', approval: 'auto' } },
          },
        },
      }),
    ).toThrow(BadRequestException);
  });

  it('rejects an unrecognized grant_scope value', () => {
    expect(() =>
      parseMcpPolicy({
        ...base,
        servers: {
          github: {
            default: base.servers.github.default,
            tools: {
              execute_code: {
                effect: 'execute',
                approval: 'prompt',
                grant_scope: 'repo_wide',
              },
            },
          },
        },
      }),
    ).toThrow(BadRequestException);
  });

  it('rejects an empty tool name', () => {
    expect(() =>
      parseMcpPolicy({
        ...base,
        servers: {
          github: {
            default: base.servers.github.default,
            tools: { '': { effect: 'read', approval: 'auto' } },
          },
        },
      }),
    ).toThrow(BadRequestException);
  });

  it('rejects an empty server id', () => {
    expect(() =>
      parseMcpPolicy({ ...base, servers: { '': base.servers.github } }),
    ).toThrow(BadRequestException);
  });

  it('keeps distinct read/write policies for two servers of the same product (RO vs write scope)', () => {
    const policy = {
      version: 1,
      revision: 'r1',
      servers: {
        'github-readonly': {
          default: { effect: 'unknown', approval: 'prompt' },
          tools: { get_file_contents: { effect: 'read', approval: 'auto' } },
        },
        'github-coder-write': {
          default: { effect: 'unknown', approval: 'prompt' },
          tools: { push_files: { effect: 'write', approval: 'prompt' } },
        },
      },
    };
    expect(parseMcpPolicy(policy)).toEqual(policy);
  });
});
