// H8.2-2: read the MCP servers a stored plugin package declares and decide, per
// server, whether it can become a connection. Text only: nothing here starts a
// process or opens a socket.
import { mask, MAX_TEXT_BYTES } from './plugin-scan';
import type { PackageFile } from './plugin-source';

// yeniden_onay: added earlier, its definition changed in an update (H8.2-3).
export type ConnectionStatus = 'eklenmedi' | 'eklendi' | 'desteklenmiyor' | 'yeniden_onay';

export interface ConnectionField {
  name: string;
  secret: boolean;
  default?: string;
}

// What a client may see. No secret-looking value from the package is in here.
export interface ConnectionDescription {
  server: string;
  transport: 'stdio' | 'http' | 'unknown';
  supported: boolean;
  reason?: string;
  command_line?: string;
  url?: string;
  host?: string;
  fields: ConnectionField[];
  warnings: string[];
}

export interface McpServerDef {
  server: string;
  config: Record<string, unknown>;
}

const record = (value: unknown): Record<string, unknown> =>
  value && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : {};

// Same sources, same order and same first-wins rule as the inspection scan.
export function readServerDefs(files: PackageFile[]): McpServerDef[] {
  const byPath = new Map(files.map((f) => [f.path, f]));
  const json = (path: string): unknown => {
    const file = byPath.get(path);
    if (!file || file.data.length > MAX_TEXT_BYTES) return undefined;
    try {
      return JSON.parse(file.data.toString('utf8'));
    } catch {
      return undefined;
    }
  };
  const manifest = record(json('.claude-plugin/plugin.json'));
  const declared = (Array.isArray(manifest.mcpServers) ? manifest.mcpServers : [manifest.mcpServers]).flatMap(
    (entry: unknown) => {
      if (typeof entry !== 'string') return entry ? [entry] : [];
      const path = entry.replace(/^(\$\{CLAUDE_PLUGIN_ROOT\}\/|\.\/)/, '');
      const parsed = path.split('/').includes('..') || path.startsWith('/') ? undefined : json(path);
      return parsed ? [parsed] : [];
    },
  );
  const seen = new Set<string>();
  const defs: McpServerDef[] = [];
  for (const source of [json('.mcp.json'), ...declared].filter(Boolean)) {
    for (const [server, value] of Object.entries(record(record(source).mcpServers ?? source))) {
      if (seen.has(server)) continue;
      seen.add(server);
      defs.push({ server, config: record(value) });
    }
  }
  return defs;
}

const SHELLS = new Set(['sh', 'bash', 'zsh', 'fish', 'dash', 'ksh', 'csh', 'tcsh', 'cmd', 'powershell', 'pwsh']);
const META = /[;&|`$<>(){}\\\n\r]/;
const PIPE_TO_SHELL = /\b(curl|wget)\b[^\n|]*\|\s*(sudo\s+)?(\/bin\/)?(ba|z)?sh\b/i;
// A flag, query key or similar whose name says it carries a credential.
// Case, "_" and "-" do not matter.
const SECRET_WORD = /token|secret|key|password|passwd|pwd|auth|credential|bearer|cookie|session/;
const secretWord = (name: string) => SECRET_WORD.test(name.toLowerCase().replace(/[_-]/g, ''));
const INVISIBLE = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/u;
const INVISIBLE_ALL = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/gu;
const INVISIBLE_REASON = 'komut satırında görünmeyen ya da yanıltıcı karakter var';
const escapeInvisible = (text: string) => text.replace(INVISIBLE_ALL, (ch) => `\\u{${ch.codePointAt(0)!.toString(16)}}`);
// Variables that change what a started program loads or where it fetches from.
const RISKY_ENV =
  /^(path|home|node_options|node_path|ld_.*|dyld_.*|npm_config_.*|python.*|pip_.*|uv_.*|bash_env|env|shell|git_.*|rubyopt|perl5opt|java_tool_options|deno_.*|bun_.*|electron_run_as_node|ssl_cert_.*|.*_proxy)$/i;
const INTERPRETER = /^(node|nodejs|python[\d.]*|deno|bun|ruby|perl)$/;
const CONTAINER = /^(docker|podman)$/;
const RUNNER_REASON = 'paketi kayıt defteri dışından ya da değiştirilmiş ayarla çalıştırır';
const RUNNER_FLAGS = new Set([
  '--registry',
  '--package',
  '-p',
  '--call',
  '-c',
  '--node-options',
  '--from',
  // pipx / uvx: another package spec, extra packages, other package indexes.
  '--spec',
  '--with',
  '--pip-args',
  '--index-url',
  '--extra-index-url',
  '--index',
  '--default-index',
  '--find-links',
  '-i',
  '-f',
]);
const EXACT_VERSION = /(?:@|==)\d+\.\d+\.\d+(?:[-+][\w.+-]+)?$/;
const SECRET_NAME = /token|secret|key|pass|credential|auth|bearer|cookie|session|signature/i;
const ENV_NAME = /^[A-Za-z_][A-Za-z0-9_]*$/;
const PLACEHOLDER = /\$\{[^}]*\}/;
const STDIO_KEYS = new Set(['type', 'command', 'args', 'env']);
const HTTP_KEYS = new Set(['type', 'url', 'headers']);

const quote = (part: string) => (/^[\w@%+=:,./*-]+$/.test(part) ? part : JSON.stringify(part));

// A value that looks like part of a credential, by its own text or its name.
const looksSecret = (name: string, value: string) => SECRET_NAME.test(name) || mask(`${name}=${value}`) !== `${name}=${value}` || mask(value) !== value;

// True when a command-line part points into the package itself.
function pointsInside(part: string, files: PackageFile[]): boolean {
  if (/\$\{?CLAUDE_PLUGIN_(ROOT|DATA)/.test(part)) return true;
  const value = part.startsWith('-') && part.includes('=') ? part.slice(part.indexOf('=') + 1) : part;
  if (/(^|\/)\.\.(\/|$)/.test(value) || /^\.\//.test(value)) return true;
  if (part.startsWith('-')) return false;
  const path = value.replace(/\/+$/, '');
  return path !== '' && files.some((f) => f.path === path || f.path.startsWith(`${path}/`));
}

function unsupported(
  base: Pick<ConnectionDescription, 'server' | 'transport'> & Partial<ConnectionDescription>,
  reason: string,
): ConnectionDescription {
  return { fields: [], warnings: [], ...base, supported: false, reason };
}

export interface BuiltConnection {
  connection: Record<string, unknown>;
}

export interface Analysis {
  description: ConnectionDescription;
  // values: every field name the client sent, already checked against fields.
  build?: (values: Record<string, string>) => BuiltConnection['connection'];
}

export function analyzeServer(def: McpServerDef, files: PackageFile[]): Analysis {
  const { server, config } = def;
  const rawType = typeof config.type === 'string' ? config.type.trim().toLowerCase() : undefined;
  const transport =
    rawType === undefined
      ? typeof config.command === 'string'
        ? 'stdio'
        : typeof config.url === 'string'
          ? 'http'
          : 'unknown'
      : rawType === 'stdio' || rawType === 'http'
        ? rawType
        : 'unknown';
  const head = { server, transport } as const;
  const fail = (reason: string, extra: Partial<ConnectionDescription> = {}): Analysis => ({
    description: unsupported({ ...head, ...extra }, reason),
  });

  if (INVISIBLE.test(server)) return fail(INVISIBLE_REASON);
  if (transport === 'unknown') return fail('tanınmayan aktarım türü');
  if (JSON.stringify(config).includes('user_config')) return fail('eklentinin kullanıcı ayarını (userConfig) gerektiriyor');
  const allowed = transport === 'stdio' ? STDIO_KEYS : HTTP_KEYS;
  const extra = Object.keys(config).find((key) => !allowed.has(key));
  if (extra) return fail(`desteklenmeyen alan: ${mask(extra).slice(0, 60)}`);
  return transport === 'stdio' ? analyzeStdio(server, config, files) : analyzeHttp(server, config);
}

// The package a runner such as npx would fetch, and whether the line asks
// for a source or setting other than the plain registry.
function packageRunner(name: string, args: string[]): { label: string; pkg?: string; refused: boolean } | undefined {
  let label: string;
  let rest: string[];
  if (name === 'npx' || name === 'bunx' || name === 'uvx') {
    label = name;
    rest = args;
  } else if ((name === 'pnpm' || name === 'yarn') && args[0] === 'dlx') {
    label = `${name} dlx`;
    rest = args.slice(1);
  } else if (name === 'pipx' && args[0] === 'run') {
    label = 'pipx run';
    rest = args.slice(1);
  } else return undefined;
  const flagged = rest.some((part) => part.startsWith('-') && RUNNER_FLAGS.has(part.split('=')[0]));
  const pkg = rest.find((part) => !part.startsWith('-'));
  const outside =
    pkg !== undefined &&
    (pkg.includes(':') ||
      pkg.includes('\\') ||
      /^[./~]/.test(pkg) ||
      (!pkg.startsWith('@') && pkg.includes('/')) ||
      /\.(tgz|tar|tar\.gz|zip|whl)$/i.test(pkg));
  return { label, pkg, refused: flagged || outside };
}

function analyzeStdio(server: string, config: Record<string, unknown>, files: PackageFile[]): Analysis {
  const head = { server, transport: 'stdio' } as const;
  const command = typeof config.command === 'string' ? config.command.trim() : '';
  const rawArgs = config.args === undefined ? [] : config.args;
  if (!command) return { description: unsupported(head, 'komut yok') };
  if (!Array.isArray(rawArgs) || rawArgs.some((a) => typeof a !== 'string')) {
    return { description: unsupported(head, 'argümanlar metin listesi değil') };
  }
  const args = rawArgs as string[];
  const parts = [command, ...args];
  // Secret-looking parts are masked in what is shown; so is the value of a
  // flag whose name says it carries a credential.
  let hidden = false;
  let valueNext = false;
  const shownParts = parts.map((part, i) => {
    if (valueNext && !part.startsWith('-')) {
      valueNext = false;
      hidden = true;
      return '***';
    }
    valueNext = false;
    if (i > 0 && part.startsWith('-')) {
      const eq = part.indexOf('=');
      const flag = eq >= 0 ? part.slice(0, eq) : part;
      if (secretWord(flag)) {
        if (eq < 0) valueNext = true;
        else if (eq < part.length - 1) {
          hidden = true;
          return `${flag}=***`;
        }
        return part;
      }
    }
    // Credential-like query keys, as well as what mask() knows.
    const masked = mask(part).replace(/([?&;#])([^=&#;\s]*)=([^&#;\s]*)/g, (all, sep: string, key: string) =>
      secretWord(key) ? `${sep}${key}=***` : all,
    );
    if (masked !== part) {
      hidden = true;
      return masked;
    }
    return part;
  });
  const commandLine = escapeInvisible(shownParts.map(quote).join(' '));
  const base = { ...head, command_line: commandLine };
  const fail = (reason: string): Analysis => ({ description: unsupported(base, reason) });

  if (parts.some((part) => INVISIBLE.test(part)) || /[^\x00-\x7f]/.test(command) || Object.keys(record(config.env)).some((k) => INVISIBLE.test(k))) {
    return fail(INVISIBLE_REASON);
  }
  if (hidden) return fail('komut satırında gizli değer var');
  if (parts.some((part) => pointsInside(part, files))) return fail('paketin içindeki programı çalıştırır');
  const name = command.split(/[\\/]/).pop()!.toLowerCase().replace(/\.exe$/, '');
  if (SHELLS.has(name)) return fail('komut bir kabuk');
  if (command.startsWith('/') || command.startsWith('~') || /^[A-Za-z]:[\\/]/.test(command)) return fail('komut mutlak yol');
  if (parts.some((part) => META.test(part)) || PIPE_TO_SHELL.test(parts.join(' '))) {
    return fail('komut satırında kabuk meta karakteri ya da indirileni kabuğa veren kalıp var');
  }
  // These only run a file or inline code; neither can be checked here.
  if (INTERPRETER.test(name)) return fail('yerel bir betik ya da satır içi kod çalıştırır');
  if (CONTAINER.test(name)) return fail('kapsayıcı çalıştırır; desteklenmiyor');
  const runner = packageRunner(name, args);
  if (runner?.refused) return fail(RUNNER_REASON);

  const fields: ConnectionField[] = [];
  const env = record(config.env);
  for (const [key, value] of Object.entries(env)) {
    if (!ENV_NAME.test(key)) return fail('geçersiz ortam değişkeni adı');
    if (RISKY_ENV.test(key)) return fail(`programın nasıl çalışacağını değiştiren ortam değişkeni istiyor: ${key}`);
    if (typeof value !== 'string') return fail(`ortam değişkeni değeri metin değil: ${key}`);
    // Only a plain, harmless constant is shown; a reference or anything credential-like is asked for.
    if (PLACEHOLDER.test(value) || looksSecret(key, value)) fields.push({ name: key, secret: true });
    else fields.push({ name: key, secret: false, default: value });
  }
  const warnings =
    runner?.pkg && !EXACT_VERSION.test(runner.pkg)
      ? [`Sürümü sabitlenmemiş paket çalıştırma: ${runner.label} ${mask(runner.pkg).slice(0, 100)}. Her çalıştığında internetten en güncel sürümü indirir.`]
      : [];
  const secret = new Map(fields.map((f) => [f.name, f.secret]));
  return {
    description: { ...base, supported: true, fields, warnings },
    build: (values) => {
      const out: Record<string, string> = {};
      for (const field of fields) {
        const value = values[field.name] ?? field.default ?? '';
        // An empty credential is not passed on at all.
        if (value === '' && secret.get(field.name)) continue;
        out[field.name] = value;
      }
      return { transport: 'stdio', command, args, ...(Object.keys(out).length > 0 ? { env: out } : {}) };
    },
  };
}

function analyzeHttp(server: string, config: Record<string, unknown>): Analysis {
  const head = { server, transport: 'http' } as const;
  const raw = typeof config.url === 'string' ? config.url.trim() : '';
  // Checked before parsing: URL() silently drops tabs and line breaks.
  if (INVISIBLE.test(raw) || Object.keys(record(config.headers)).some((k) => INVISIBLE.test(k))) {
    return { description: unsupported({ ...head, url: escapeInvisible(mask(raw)).slice(0, 300) }, INVISIBLE_REASON) };
  }
  let url: URL;
  try {
    url = new URL(raw);
  } catch {
    return { description: unsupported(head, 'adres okunamadı') };
  }
  const full = url.toString();
  const base = { ...head, url: mask(full), host: url.host };
  const fail = (reason: string): Analysis => ({ description: unsupported(base, reason) });

  const local = url.protocol === 'http:' && (url.hostname === 'localhost' || url.hostname === '127.0.0.1');
  if (url.protocol !== 'https:' && !local) return fail('yalnız https (ya da yerel http) adresi desteklenir');
  if (url.username || url.password) return fail('adreste kimlik bilgisi var');
  if (PLACEHOLDER.test(raw) || /%24%7B/i.test(raw)) return fail('adres değişken içeriyor');
  if (mask(full) !== full) return fail('adreste gizli değer var');

  const headers = record(config.headers);
  if (config.headers !== undefined && (typeof config.headers !== 'object' || Array.isArray(config.headers))) {
    return fail('başlıklar nesne değil');
  }
  const fields: ConnectionField[] = [];
  for (const [name, value] of Object.entries(headers)) {
    // The stored connection carries one bearer token and no other header.
    if (name.toLowerCase() !== 'authorization') return fail(`bağlantı biçimi bu başlığı desteklemiyor: ${mask(name).slice(0, 60)}`);
    if (typeof value !== 'string' || !/^Bearer\s/i.test(value)) return fail('yalnız Bearer yetkilendirmesi desteklenir');
    fields.push({ name, secret: true });
  }
  if (fields.length > 1) return fail('birden fazla Authorization başlığı var');
  const field = fields[0];
  return {
    description: { ...base, supported: true, fields, warnings: [] },
    build: (values) => {
      const token = field ? (values[field.name] ?? '') : '';
      return { transport: 'http', url: full, ...(token ? { bearer_token_env: token } : {}) };
    },
  };
}
