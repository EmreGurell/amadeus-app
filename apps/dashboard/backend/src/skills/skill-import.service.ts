import { BadRequestException, Inject, Injectable } from '@nestjs/common';
import { spawn } from 'node:child_process';
import { createWriteStream } from 'node:fs';
import { Readable } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import { StringDecoder } from 'node:string_decoder';
import { lstat, mkdir, mkdtemp, readFile, realpath, rm, readdir } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { isAbsolute, join, relative, sep } from 'node:path';
import { eq, and } from 'drizzle-orm';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { withoutSecretEnv } from '../secret-env';
import { skills } from '../db/schema';
import { gatewayAuthHeaders, gatewayUrl } from '../gateway-client';

// The two AI calls below hand the model text from a repository nobody has
// vetted, so the turn gets no tools, no MCP server, no settings, hooks or
// plugins (H8.2-0): the text can only be answered, never acted on. The same
// flags the gateway's own tool-less turns use (cliexec.toolLessClaudeArgs).
const TEXT_ONLY_CLAUDE_ARGS = [
  '--tools', '', '--strict-mcp-config', '--mcp-config', '{"mcpServers":{}}',
  '--setting-sources', '', '--settings', '{"disableAllHooks":true,"enabledPlugins":{}}',
  '--disable-slash-commands', '--no-chrome', '--no-session-persistence',
];
import type { SkillType } from './skills.service';

// Share one budget across clone, tree discovery and lazy blob downloads so
// the client can allow for discovery + AI with a predictable upper bound.
const DISCOVERY_TIMEOUT_MS = 120_000;
const MAX_GIT_ERROR_CHARS = 8_192;

// Candidate-file marker basenames the walk looks for - real skill/plugin/
// mcp indicator filenames, not an exhaustive tree dump (see walkCandidates).
const MARKER_BASENAMES = new Set(['SKILL.md', 'plugin.json', '.mcp.json']);
const SKIP_DIR_NAMES = new Set(['.git', 'node_modules', 'vendor', 'dist', 'build', '.venv']);
const MAX_CANDIDATES = 40; // bound the AI prompt size on a huge monorepo
const MAX_DIR_ENTRIES_VISITED = 20_000; // bound walk time on a huge monorepo
// MAX_STORED_CONTENT_CHARS bounds what's read into memory/returned as the
// candidate's real, savable content - generous, real SKILL.md files are
// small, this only guards against a pathological huge file.
const MAX_STORED_CONTENT_CHARS = 50_000;
// MAX_PROMPT_EXCERPT_CHARS is what actually goes INTO the AI classification
// prompt per file - a real bug found dogfooding (2026-08-23): the first cut
// fed up to 20,000 chars x 40 candidates (~800KB) into one prompt, which
// took over 2 minutes and hit AI_ROUTE_TIMEOUT_MS, burning real quota for
// nothing. Classification only needs a file's frontmatter/opening, not its
// entire body - the real full content (MAX_STORED_CONTENT_CHARS) is still
// what gets saved, this cap only shrinks what the model has to read.
const MAX_PROMPT_EXCERPT_CHARS = 600;
const AI_ROUTE_TIMEOUT_MS = 120_000;
// MAX_DRAFT_TEXT_CHARS bounds draftFromText's input - a pasted conversation
// excerpt, not a whole transcript dump; generous but not unbounded so one
// call can't accidentally burn an oversized prompt the way the pre-fix
// classification prompt did (see MAX_PROMPT_EXCERPT_CHARS above).
const MAX_DRAFT_TEXT_CHARS = 20_000;

export interface DetectedSkillCandidate {
  type: SkillType;
  name: string;
  description: string;
  // source_path: repo-relative path this candidate came from ("" for a
  // repo-level signal with no single file, e.g. a package.json MCP
  // dependency with no separate .mcp.json).
  source_path: string;
  content: string | null; // type=prompt: real file text, verbatim (never AI-generated)
  connection: unknown | null; // type=mcp: parsed from .mcp.json or best-effort guess, never AI-generated
  existing_skill_id: string | null;
}

export interface DetectResult {
  ref: string; // resolved commit SHA, not the floating branch/tag name
  candidates: DetectedSkillCandidate[];
}

interface FileCandidate {
  relPath: string; // repo-relative, e.g. "skills/accessibility/SKILL.md"
  absPath: string;
  basename: string;
  content: string;
}

// SkillDraft is the strict JSON shape draftFromText asks the AI for (M3
// spec 3e, "Konuşmadan ve göstererek skill oluşturma"). Unlike
// DetectedSkillCandidate above, content here IS AI-generated - that is the
// whole point of this endpoint (distill a description into a reusable
// procedure) - but it never gets saved on its own: draftFromText only
// returns a draft, the dashboard opens it in the normal editable create
// form (same one a hand-written skill goes through) and the user reviews/
// edits before POST /skills actually persists anything. That review step
// is where the spec's "anlaşılmayan adımlar uydurulmaz, sorulur" and "tek
// seferlik değerler değiştirilebilir girdiye dönüştürülür" rules get
// enforced by a human, not the model.
export interface SkillDraft {
  name: string;
  description: string;
  content: string;
}

// AiClassification is the strict JSON shape the AI classification prompt
// asks for - one entry per file candidate the model judged to be a real,
// importable skill (it may skip candidates it judges to be noise, e.g. an
// unrelated .mcp.json fixture in a test directory).
interface AiClassification {
  file_path: string; // must exactly match a FileCandidate.relPath (or "" for the repo-level signal)
  type: SkillType;
  name: string;
  description: string;
}

@Injectable()
export class SkillImportService {
  constructor(@Inject(DB) private readonly db: DrizzleDb) {}

  // detect discovers skill/plugin/mcp markers through a blobless clone
  // into a throwaway temp dir, asks a real Claude call (via the
  // gateway's account pool - no separate API key) to classify which
  // candidates are genuine skills and to write a name+description for each,
  // then returns the full list for the dashboard to show as a picker
  // (Amadeus#13, redesigned 2026-08-23 after dogfooding found a single-repo-
  // one-skill assumption breaks on real multi-skill monorepos). The AI never
  // generates file content or connection details - those are always read
  // verbatim from the real cloned files, only classification/naming is
  // delegated to it (bounds hallucination to "wrong skill name/description",
  // never "fabricated skill content").
  async detect(repoUrl: string, ref?: string): Promise<DetectResult> {
    if (typeof repoUrl !== 'string' || repoUrl.trim().length === 0) {
      throw new BadRequestException('repo_url boş olamaz');
    }

    const dir = await mkdtemp(join(tmpdir(), 'amadeus-skill-import-'));
    try {
      const deadline = Date.now() + DISCOVERY_TIMEOUT_MS;
      await this.clone(repoUrl, ref, dir, deadline);
      const resolvedRef = (await this.discoveryGit(['rev-parse', 'HEAD'], dir, deadline, 'Commit çözümleme')).trim();
      await this.materializeDiscoveryFiles(dir, deadline);
      const fileCandidates = await this.walkCandidates(dir);
      const mcpPackageSignal = await this.detectMcpPackageSignal(dir);

      if (fileCandidates.length === 0 && !mcpPackageSignal) {
        return { ref: resolvedRef, candidates: [] };
      }

      const classifications = await this.classifyWithAi(fileCandidates, mcpPackageSignal);
      const candidates = await this.buildCandidates(
        repoUrl,
        fileCandidates,
        mcpPackageSignal,
        classifications,
      );

      return { ref: resolvedRef, candidates };
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  }

  // draftFromText (M3 spec 3e) distills a pasted description or chat
  // excerpt into an editable skill draft - a real Claude call (same
  // gateway account pool as detect() above, no separate API key), never
  // saved directly (see SkillDraft's doc comment). Returns a null-ish
  // fallback draft (empty content, description carries the failure) rather
  // than throwing on an AI/parse failure - the dashboard then opens the
  // create form pre-filled with just the failure note instead of blocking
  // the user from writing the skill by hand.
  async draftFromText(text: string): Promise<SkillDraft> {
    if (typeof text !== 'string' || text.trim().length === 0) {
      throw new BadRequestException('text boş olamaz');
    }
    const excerpt = text.trim().slice(0, MAX_DRAFT_TEXT_CHARS);

    const prompt = this.buildDraftPrompt(excerpt);
    let output: string;
    try {
      const res = await fetch(`${gatewayUrl()}/v1/route`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', ...gatewayAuthHeaders() },
        body: JSON.stringify({ brand: 'claude', prompt, args: TEXT_ONLY_CLAUDE_ARGS }),
        signal: AbortSignal.timeout(AI_ROUTE_TIMEOUT_MS),
      });
      if (!res.ok) {
        return { name: '', description: 'Taslak oluşturulamadı - gateway isteği başarısız oldu.', content: '' };
      }
      const body = (await res.json()) as { output?: string };
      output = body.output ?? '';
    } catch {
      return { name: '', description: 'Taslak oluşturulamadı - gateway\'e ulaşılamadı.', content: '' };
    }

    const draft = parseDraftJson(output);
    return draft ?? { name: '', description: 'Taslak ayrıştırılamadı - yanıt beklenen JSON şeklinde değildi.', content: '' };
  }

  private buildDraftPrompt(text: string): string {
    return [
      'Aşağıdaki metin bir konuşma alıntısı ya da bir işin serbest metinle tarifi.',
      'Bunu, bir ajanın tekrar tekrar kullanabileceği bir SKILL.md taslağına dönüştür.',
      '',
      'Kurallar:',
      '- Metinde AÇIKÇA belirtilmeyen bir adımı ya da aracı UYDURMA. Belirsiz/eksik bir',
      '  yer varsa content içine "[BELİRSİZ: ne eksik]" şeklinde açık bir işaretleyici koy -',
      '  kullanıcı taslağı düzenlerken bunu görüp tamamlayacak.',
      '- Tek seferlik somut değerleri (bir proje adı, bir dosya yolu gibi) content içinde',
      '  "{{DEĞİŞKEN_ADI}}" biçiminde bir yer tutucuya çevir, olduğu gibi bırakma.',
      '- content Türkçe, Markdown, şu bölümleri içersin: "## Amaç", "## Adımlar" (numaralı',
      '  liste), "## Gereken araçlar", "## Beklenen sonuç".',
      '- name kısa ve açıklayıcı olsun (2-4 kelime), description tek cümle olsun.',
      '',
      'ÇIKTI SADECE şu JSON şemasında bir obje olsun, başka hiçbir metin yazma:',
      '{"name": "...", "description": "...", "content": "..."}',
      '',
      '### Metin',
      text,
    ].join('\n');
  }

  private async clone(repoUrl: string, ref: string | undefined, dir: string, deadline: number): Promise<void> {
    const args = ['clone', '--depth', '1', '--filter=blob:none', '--no-checkout', '--quiet'];
    if (ref) args.push('--branch', ref);
    args.push('--', repoUrl, dir);
    await this.discoveryGit(args, dir, deadline, 'Repo clone');
  }

  private async discoveryGit(
    args: string[],
    dir: string,
    deadline: number,
    step: string,
    consume?: (stdout: Readable) => Promise<void>,
  ): Promise<string> {
    const remaining = deadline - Date.now();
    if (remaining <= 0) throw new BadRequestException(`${step} zaman aşımına uğradı (120 sn).`);
    // No shell, checkout, hooks or content filters: only selected Git blobs
    // reach the temporary working tree. Stream output to avoid maxBuffer
    // failures on a large tree (or a large marker file).
    // execFile does not forward detached to spawn. Use spawn for every
    // discovery step so lazy-fetch helpers share a killable process group.
    // Keep the child referenced so Node still reaps it on exit.
    // git needs none of the backend's credentials, and a hook or a lazy-fetch
    // helper it runs would inherit them.
    const child = spawn('git', args, {
      cwd: dir,
      detached: true,
      shell: false,
      env: withoutSecretEnv(process.env),
    });
    let stderr = '';
    let stdout = '';
    child.stderr!.on('data', (chunk: Buffer) => {
      stderr = (stderr + chunk.toString('utf8')).slice(0, MAX_GIT_ERROR_CHARS);
    });
    const exited = new Promise<void>((resolve, reject) => {
      child.on('error', reject);
      child.on('close', (code, signal) => {
        if (code === 0) resolve();
        else reject(new Error(signal === 'SIGKILL' ? 'timeout' : `exit ${code}`));
      });
    });
    child.stdin!.end();
    let deadlineExpired = false;
    let timer: ReturnType<typeof setTimeout>;
    const timeout = new Promise<never>((_, reject) => {
      timer = setTimeout(() => {
        deadlineExpired = true;
        try {
          if (child.pid === undefined) child.kill('SIGKILL');
          else process.kill(-child.pid, 'SIGKILL');
        } catch {
          // The group may already be gone (ESRCH), or group kills may be
          // unavailable. Killing the direct child is a best-effort fallback.
          try { child.kill('SIGKILL'); } catch { /* already gone */ }
        }
        // Descendants may hold these pipes open after the direct child
        // exits. Release consumers without waiting for the close event.
        child.stdout!.unpipe();
        child.stderr!.unpipe();
        child.stdout!.destroy();
        child.stderr!.destroy();
        reject(new Error('timeout'));
      }, remaining);
    });
    try {
      await Promise.race([
        timeout,
        Promise.all([
          exited,
          consume ? consume(child.stdout!) : (async () => {
            for await (const chunk of child.stdout!) stdout += chunk.toString();
          })(),
        ]),
      ]);
      return stdout;
    } catch (error) {
      if (!deadlineExpired) {
        child.kill('SIGKILL');
        await exited.catch(() => {});
      }
      const timedOut = deadlineExpired || Date.now() >= deadline || (error instanceof Error && error.message === 'timeout');
      let reason = 'Git işlemi başarısız oldu.';
      if (timedOut) reason = 'zaman aşımına uğradı (120 sn).';
      else if (/remote branch .* not found|couldn.t find remote ref/i.test(stderr)) {
        reason = 'İstenen branch veya tag bulunamadı.';
      } else if (/not found|does not exist|not appear to be a git repository|authentication failed|could not read Username|permission denied/i.test(stderr)) {
        reason = 'Repo bulunamadı veya private repo için git erişimi yok.';
      } else if (/could not resolve|unable to access|failed to connect|connection|SSL|TLS/i.test(stderr)) {
        reason = 'Git sunucusuna bağlanılamadı; ağ veya TLS hatası.';
      }
      // Raw git errors can contain credential-bearing URLs; keep them out
      // of HTTP responses while still identifying the failing step/reason.
      throw new BadRequestException(`${step}: ${reason}`);
    } finally {
      clearTimeout(timer!);
    }
  }

  private async materializeDiscoveryFiles(dir: string, deadline: number): Promise<void> {
    const selected: { path: string; oid: string }[] = [];
    const directories = new Set<string>();
    let visited = 0;
    let markers = 0;
    await this.discoveryGit(['ls-tree', '-r', '-z', 'HEAD'], dir, deadline, 'Repo ağacını listeleme', async (stdout) => {
      const decoder = new StringDecoder('utf8');
      let pending = '';
      for await (const chunk of stdout) {
        pending += decoder.write(chunk as Buffer);
        let end: number;
        while ((end = pending.indexOf('\0')) !== -1) {
          const entry = pending.slice(0, end);
          pending = pending.slice(end + 1);
          const match = /^(100644|100755) blob ([0-9a-f]+)\t([\s\S]+)$/.exec(entry);
          if (!match) continue; // includes mode 120000 symlinks and submodules
          const [, , oid, path] = match;
          const parts = path.split('/');
          if (parts.some((part) => !part || part === '.' || part === '..' || SKIP_DIR_NAMES.has(part))) continue;
          const manifest = path === 'package.json' || path === 'pyproject.toml';
          // Root manifests were always checked separately from the bounded walk.
          if (manifest) selected.push({ path, oid });
          if (visited >= MAX_DIR_ENTRIES_VISITED || markers >= MAX_CANDIDATES) continue;
          for (let i = 1; i < parts.length; i++) {
            const parent = parts.slice(0, i).join('/');
            if (!directories.has(parent)) { directories.add(parent); visited++; }
            if (visited >= MAX_DIR_ENTRIES_VISITED) break;
          }
          if (visited >= MAX_DIR_ENTRIES_VISITED) continue;
          visited++;
          if (MARKER_BASENAMES.has(parts[parts.length - 1])) {
            selected.push({ path, oid });
            markers++;
          }
        }
      }
    });

    const root = await realpath(dir);
    for (const { path, oid } of selected) {
      const target = join(root, path);
      const parent = join(target, '..');
      await mkdir(parent, { recursive: true });
      if (!await this.resolveRepoPath(root, parent)) continue;
      await this.discoveryGit(['cat-file', 'blob', oid], dir, deadline, 'Aday dosyayı indirme', async (stdout) => {
        await pipeline(stdout, createWriteStream(target, { flags: 'wx' }));
      });
    }
  }

  private async resolveRepoPath(root: string, path: string): Promise<string | null> {
    const resolved = await realpath(path);
    const rel = relative(root, resolved);
    // A string prefix would also admit a sibling such as "repo-outside".
    if (rel === '..' || rel.startsWith(`..${sep}`) || isAbsolute(rel)) return null;
    return resolved;
  }

  private async readRepoFile(root: string, path: string): Promise<string | null> {
    try {
      const info = await lstat(path);
      if (info.isSymbolicLink() || !info.isFile()) return null;
      const resolved = await this.resolveRepoPath(root, path);
      if (!resolved) return null;
      return await readFile(resolved, 'utf8');
    } catch {
      return null; // broken links and unreadable files must not abort the import
    }
  }

  // walkCandidates recursively scans dir for MARKER_BASENAMES, skipping
  // heavy/irrelevant directories - bounded on both entries-visited and
  // candidates-found so a huge monorepo can't produce a runaway prompt.
  private async walkCandidates(dir: string): Promise<FileCandidate[]> {
    const found: FileCandidate[] = [];
    const root = await realpath(dir).catch(() => null);
    if (!root) return found;
    let visited = 0;

    const walk = async (current: string): Promise<void> => {
      if (found.length >= MAX_CANDIDATES || visited >= MAX_DIR_ENTRIES_VISITED) return;
      let entries;
      try {
        const info = await lstat(current);
        if (info.isSymbolicLink() || !info.isDirectory()) return;
        const resolved = await this.resolveRepoPath(root, current);
        if (!resolved) return;
        entries = await readdir(resolved, { withFileTypes: true });
      } catch {
        return;
      }
      for (const entry of entries) {
        if (found.length >= MAX_CANDIDATES || visited >= MAX_DIR_ENTRIES_VISITED) return;
        visited++;
        if (entry.isSymbolicLink()) continue;
        if (entry.isDirectory()) {
          if (SKIP_DIR_NAMES.has(entry.name)) continue;
          await walk(join(current, entry.name));
          continue;
        }
        if (!entry.isFile() || !MARKER_BASENAMES.has(entry.name)) continue;
        const absPath = join(current, entry.name);
        const content = await this.readRepoFile(root, absPath);
        if (content === null) continue;
        found.push({
          relPath: relative(dir, absPath),
          absPath,
          basename: entry.name,
          content: content.slice(0, MAX_STORED_CONTENT_CHARS),
        });
      }
    };

    await walk(dir);
    return found;
  }

  // detectMcpPackageSignal is the same deterministic dependency check the
  // old single-result heuristic used - kept as-is (a real MCP SDK dependency
  // is a strong, reliable signal a plain marker-file glob won't catch, e.g.
  // a repo whose MCP server registration lives entirely in source code, no
  // .mcp.json checked in). Returns a best-effort connection guess alongside
  // the signal - the AI prompt is told this exists, but never asked to
  // invent the connection itself.
  private async detectMcpPackageSignal(
    dir: string,
  ): Promise<{ connection: unknown } | null> {
    const root = await realpath(dir).catch(() => null);
    if (!root) return null;
    const pkgText = await this.readRepoFile(root, join(dir, 'package.json'));
    if (pkgText !== null) {
      try {
        const pkg = JSON.parse(pkgText);
        const deps = { ...pkg.dependencies, ...pkg.devDependencies };
        const isMcp = Object.keys(deps).some((name) =>
          name.startsWith('@modelcontextprotocol/sdk'),
        );
        if (isMcp) {
          const connection =
            pkg.bin && pkg.name
              ? { transport: 'stdio', command: 'npx', args: ['-y', pkg.name] }
              : null;
          return { connection };
        }
      } catch {
        // fall through to pyproject check
      }
    }

    const pyprojectText = await this.readRepoFile(root, join(dir, 'pyproject.toml'));
    if (pyprojectText !== null) {
      try {
        // TOML-parser-free string check: precise enough for a repo-level
        // yes/no signal. Matches `mcp = "..."` (a table key) and
        // `"mcp"`/`"mcp>=1.0"` style dependency-array entries, without
        // matching unrelated names like "mcp-server-git".
        if (/^\s*mcp\s*=/m.test(pyprojectText) || /["']mcp(?:["'<>=~!])/.test(pyprojectText)) {
          return { connection: null };
        }
      } catch {
        // no signal
      }
    }

    return null;
  }

  // classifyWithAi asks a real Claude call (routed through the gateway's
  // account pool, not a separate API key - reuses the existing accounts.yaml
  // pool exactly like any other agent/role request) to decide which
  // candidates are genuine skills and to write a name+description for each.
  // Returns [] on non-timeout AI/parse failures - the picker then
  // simply shows nothing rather than blocking the whole import on an AI
  // hiccup; the user can retry.
  private async classifyWithAi(
    fileCandidates: FileCandidate[],
    mcpPackageSignal: { connection: unknown } | null,
  ): Promise<AiClassification[]> {
    const prompt = this.buildClassificationPrompt(fileCandidates, mcpPackageSignal);

    const signal = AbortSignal.timeout(AI_ROUTE_TIMEOUT_MS);
    let output: string;
    try {
      const res = await fetch(`${gatewayUrl()}/v1/route`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', ...gatewayAuthHeaders() },
        body: JSON.stringify({ brand: 'claude', prompt, args: TEXT_ONLY_CLAUDE_ARGS }),
        signal,
      });
      if (!res.ok) return [];
      const body = (await res.json()) as { output?: string };
      output = body.output ?? '';
    } catch (error) {
      if (signal.aborted || (typeof error === 'object' && error !== null && 'name' in error && ['TimeoutError', 'AbortError'].includes(String(error.name)))) {
        throw new BadRequestException('AI sınıflandırması zaman aşımına uğradı (120 sn).');
      }
      return [];
    }

    return parseClassificationJson(output);
  }

  private buildClassificationPrompt(
    fileCandidates: FileCandidate[],
    mcpPackageSignal: { connection: unknown } | null,
  ): string {
    // Excerpt only - classification needs frontmatter/opening lines, not a
    // file's entire body (see MAX_PROMPT_EXCERPT_CHARS's doc comment - a
    // real prior bug fed full content here and timed out on a large repo).
    const sections = fileCandidates.map((c) => {
      const excerpt = c.content.slice(0, MAX_PROMPT_EXCERPT_CHARS);
      const truncated = c.content.length > MAX_PROMPT_EXCERPT_CHARS ? '\n[...devamı kesildi]' : '';
      return `### Dosya: ${c.relPath}\n\`\`\`\n${excerpt}${truncated}\n\`\`\``;
    });
    if (mcpPackageSignal) {
      sections.push(
        '### Repo sinyali: package.json/pyproject.toml bir MCP SDK bağımlılığı içeriyor (dosya yolu yok, tüm repo bir MCP sunucusu olabilir)',
      );
    }

    return [
      'Bir GitHub reposunda bulunan olası skill/plugin/MCP dosyalarını inceliyorsun.',
      'Her biri için GERÇEK, kullanılabilir bir skill/plugin/MCP-sunucusu olup olmadığına karar ver -',
      'test fixture\'ı, örnek/dokümantasyon parçası ya da ilgisiz bir dosyaysa listeye ekleme.',
      'Gerçek olanlar için: tip ("prompt" ya da "mcp"), temiz bir isim, ve 1-2 cümlelik Türkçe açıklama üret.',
      '',
      'ÇIKTI SADECE şu JSON şemasında bir array olsun, başka hiçbir metin yazma:',
      '[{"file_path": "<yukarıdaki dosya yollarından biri, ya da repo sinyali için boş string \\"\\">", "type": "prompt"|"mcp", "name": "...", "description": "..."}]',
      '',
      ...sections,
    ].join('\n');
  }

  // buildCandidates turns the AI's classification back into full
  // DetectedSkillCandidate objects, grounding every field that could be
  // security/correctness-sensitive in REAL data, never the AI's own text:
  // content is the real file's verbatim text (or null for a whole-repo
  // case), connection is parsed from the real .mcp.json or the deterministic
  // package.json guess. A classification whose file_path doesn't match a
  // known candidate is dropped (guards against a hallucinated/invented path).
  private async buildCandidates(
    repoUrl: string,
    fileCandidates: FileCandidate[],
    mcpPackageSignal: { connection: unknown } | null,
    classifications: AiClassification[],
  ): Promise<DetectedSkillCandidate[]> {
    const byPath = new Map(fileCandidates.map((c) => [c.relPath, c]));
    const out: DetectedSkillCandidate[] = [];

    for (const cls of classifications) {
      if (cls.file_path === '' && mcpPackageSignal) {
        out.push(
          await this.toDetectedCandidate(repoUrl, {
            type: 'mcp',
            name: cls.name,
            description: cls.description,
            source_path: '',
            content: null,
            connection: mcpPackageSignal.connection,
          }),
        );
        continue;
      }

      const file = byPath.get(cls.file_path);
      if (!file) continue; // hallucinated/invalid path - drop, never trust blindly

      if (file.basename === 'SKILL.md') {
        out.push(
          await this.toDetectedCandidate(repoUrl, {
            type: 'prompt',
            name: cls.name,
            description: cls.description,
            source_path: file.relPath,
            content: file.content,
            connection: null,
          }),
        );
      } else if (file.basename === 'plugin.json') {
        // A real plugin structure (assets/commands/subagents beyond one
        // file) - content stays null so Materialize does a full clone
        // (internal/skills.Materialize's content-priority fix, adım 9).
        out.push(
          await this.toDetectedCandidate(repoUrl, {
            type: 'prompt',
            name: cls.name,
            description: cls.description,
            source_path: file.relPath,
            content: null,
            connection: null,
          }),
        );
      } else if (file.basename === '.mcp.json') {
        out.push(
          await this.toDetectedCandidate(repoUrl, {
            type: 'mcp',
            name: cls.name,
            description: cls.description,
            source_path: file.relPath,
            content: null,
            connection: parseMcpJsonConnection(file.content),
          }),
        );
      }
    }

    return out;
  }

  private async toDetectedCandidate(
    repoUrl: string,
    partial: Omit<DetectedSkillCandidate, 'existing_skill_id'>,
  ): Promise<DetectedSkillCandidate> {
    const existing = this.db
      .select({ id: skills.id })
      .from(skills)
      .where(and(eq(skills.repo_url, repoUrl), eq(skills.source_path, partial.source_path)))
      .get();
    return { ...partial, existing_skill_id: existing?.id ?? null };
  }
}

// parseClassificationJson strips a markdown code fence if present (models
// sometimes wrap JSON in ```json ... ``` despite being asked not to) and
// parses the array - returns [] on any malformed shape rather than throwing,
// since a classification failure degrades to "empty picker", not a 500.
function parseClassificationJson(raw: string): AiClassification[] {
  const fenceMatch = raw.match(/```(?:json)?\s*([\s\S]*?)```/);
  const text = (fenceMatch ? fenceMatch[1] : raw).trim();
  try {
    const parsed = JSON.parse(text);
    if (!Array.isArray(parsed)) return [];
    return parsed.filter(
      (c): c is AiClassification =>
        c &&
        typeof c.file_path === 'string' &&
        (c.type === 'prompt' || c.type === 'mcp') &&
        typeof c.name === 'string' &&
        typeof c.description === 'string',
    );
  } catch {
    return [];
  }
}

// parseDraftJson mirrors parseClassificationJson's fence-stripping/
// malformed-shape handling - returns null (not []) on failure since a
// single draft, unlike a candidate list, has no sensible empty value;
// draftFromText turns a null here into its own explicit failure draft.
function parseDraftJson(raw: string): SkillDraft | null {
  const fenceMatch = raw.match(/```(?:json)?\s*([\s\S]*?)```/);
  const text = (fenceMatch ? fenceMatch[1] : raw).trim();
  try {
    const parsed = JSON.parse(text);
    if (
      parsed &&
      typeof parsed.name === 'string' &&
      typeof parsed.description === 'string' &&
      typeof parsed.content === 'string'
    ) {
      return { name: parsed.name, description: parsed.description, content: parsed.content };
    }
    return null;
  } catch {
    return null;
  }
}

// parseMcpJsonConnection reads the first server entry out of a real
// .mcp.json file's own "mcpServers" map - grounded in the file's actual
// shape rather than guessed, since .mcp.json already carries real
// command/args/env (or url) values.
function parseMcpJsonConnection(raw: string): unknown | null {
  try {
    const parsed = JSON.parse(raw);
    const servers = parsed.mcpServers;
    if (!servers || typeof servers !== 'object') return null;
    const firstKey = Object.keys(servers)[0];
    if (!firstKey) return null;
    const server = servers[firstKey];
    if (server.url) {
      return { transport: 'http', url: server.url, bearer_token_env: server.bearer_token_env };
    }
    return { transport: 'stdio', command: server.command, args: server.args ?? [], env: server.env };
  } catch {
    return null;
  }
}
