// Starts a built gateway in an empty home and has a bot without any CLI use its
// tools there, against a model server this script plays itself. No network, no
// account. CI runs it on Windows, where most of the Go tests cannot run (they
// use sh scripts as stand-ins).
//
//   node scripts/ci/gateway-smoke.mjs <gateway binary> [--clis]
//
// --clis also starts a sign-in and a chat with claude, codex and agy. It needs
// them installed and opens sign-in pages, so it is for a throwaway machine.
import { execFileSync, spawn } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";

const [binary, ...flags] = process.argv.slice(2);
const home = mkdtempSync(join(tmpdir(), "amadeus-smoke-"));
const data = join(home, ".amadeus-app");
const project = join(home, "proje klasörü");
mkdirSync(data);
mkdirSync(project);
// As the package names them (bundled.rs, workdir_roots), without a Documents folder.
const own = ["work", "workers", join("harness", "chat-stream", "workspaces")].map((dir) => join(data, dir));
for (const dir of [...own, join(home, ".gizli"), join(home, "Library")]) mkdirSync(dir, { recursive: true });

// The person's projects elsewhere on the computer (Windows).
const windows = process.platform === "win32";
const drives = windows ? ["C:\\", "D:\\"].filter((drive) => existsSync(drive)) : [];
const outside = drives.map((drive) => mkdtempSync(join(drive, "amadeus smoke ")));

// The model: writes a file, edits it, reads it with a command, then repeats what it got.
const text = "kaydedildi, \"tırnak\" ve ş";
const steps = [
  ["Write", { path: "not.txt", content: "bir\n" }],
  ["Read", { path: "not.txt" }],
  ["Edit", { path: "not.txt", old_string: "bir", new_string: text }],
  ["Bash", { command: "cat not.txt" }],
  ["Grep", { pattern: "tırnak", output_mode: "content" }],
  ["Bash", { command: "cat ~/.ssh/id_rsa" }], // refused in every mode
];
const results = [];
const model = createServer((req, res) => {
  let body = "";
  req.on("data", (part) => (body += part)).on("end", () => {
    if (req.method === "GET") return res.end(JSON.stringify({ data: [{ id: "deneme" }] }));
    const messages = JSON.parse(body).messages;
    const done = messages.filter((message) => message.role === "tool");
    results.splice(0, results.length, ...done.map((message) => JSON.stringify(message.content)));
    const step = steps[done.length];
    const delta = step
      ? { tool_calls: [{ index: 0, id: `call_${done.length}`, type: "function", function: { name: step[0], arguments: JSON.stringify(step[1]) } }] }
      : { content: "bitti" };
    res.writeHead(200, { "content-type": "text/event-stream" });
    for (const choice of [{ index: 0, delta }, { index: 0, delta: {}, finish_reason: step ? "tool_calls" : "stop" }]) {
      res.write(`data: ${JSON.stringify({ id: "x", object: "chat.completion.chunk", model: "deneme", choices: [choice] })}\n\n`);
    }
    res.end("data: [DONE]\n\n");
  });
});
await new Promise((ready) => model.listen(0, "127.0.0.1", ready));

writeFileSync(join(data, "accounts.yaml"), JSON.stringify({ accounts: [
  { id: "lmstudio-1", brand: "lmstudio", active: true, local: true, base_url: `http://127.0.0.1:${model.address().port}/v1`, model: "deneme" },
  { id: "claude-1", brand: "claude", command: "claude", config_env: "CLAUDE_CONFIG_DIR", active: true },
  { id: "codex-1", brand: "codex", command: "codex", config_env: "CODEX_HOME", active: true },
  { id: "antigravity-1", brand: "antigravity", command: "agy", config_env: "AMADEUS_ANTIGRAVITY_DIR", active: true },
] }));
writeFileSync(join(data, "agents.yaml"), JSON.stringify({ agents: [{ id: "bot", name: "Bot", persona: "p", task: "t", brand: "lmstudio", account_id: "lmstudio-1", engine: "native", approval_mode: "full_auto", model: "deneme" }] }));
const key = "smoke-key-smoke-key-smoke-key-1234567";
const base = "http://127.0.0.1:18911";
const paths = { accounts: "accounts.yaml", agents: "agents.yaml", roles: "roles.yaml", "receipt-dir": "receipts", "vault-config": "vault-config.json", "vault-clone": "vault-clone", "vault-index": "vault-index", "approval-log": "approvals.jsonl", "worktree-base-dir": "work", "skills-dir": "skills", "accounts-config-base-dir": "accounts", "harness-dir": "harness", "attachments-dir": "attachments", "secrets-dir": ".secrets" };
const gateway = spawn(resolve(binary), [
  "-addr", "127.0.0.1:18911", "-allowed-workdir-roots", [...own, home, ...(windows ? ["*:\\"] : [])].join(","), "-allowed-origins", "none", "-mcp-mediation-canary-agents", "*", "-chat-journal",
  ...Object.entries(paths).flatMap(([name, file]) => [`-${name}`, join(data, file)]),
], {
  cwd: data, windowsHide: true, stdio: ["ignore", "pipe", "pipe"],
  env: { ...process.env, HOME: flags.includes("--clis") ? process.env.HOME ?? process.env.USERPROFILE : home, AMADEUS_GATEWAY_TOKEN: key, AMADEUS_BASH_SANDBOX: "auto" },
});
let log = "";
gateway.stdout.on("data", (part) => (log += part));
gateway.stderr.on("data", (part) => (log += part));

const clean = (value) => String(value).replace(/\?\S+/g, "?…").replace(/[A-Z0-9]{4}-[A-Z0-9]{5}/g, "CODE");
const wait = (ms) => new Promise((done) => setTimeout(done, ms));
async function call(method, path, body) {
  const response = await fetch(base + path, { method, body: body && JSON.stringify(body), headers: { authorization: `Bearer ${key}`, "content-type": "application/json" }, signal: AbortSignal.timeout(150_000) });
  return { status: response.status, body: await response.text() };
}
const chat = (brand, prompt, workdir = project, id = `smoke-${brand}`) => call("POST", "/v1/chat/stream", { ...(brand === "lmstudio" ? { agent_id: "bot" } : { brand, account_id: `${brand}-1` }), prompt, session_id: id, conversation_id: id, client_message_id: `m-${id}`, ...(workdir && { workdir }), approval_mode: "full_auto" });

let failed = false;
const check = (name, ok, detail) => {
  failed ||= !ok;
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok ? "" : `\n${clean(detail)}`}`);
};
try {
  for (let i = 0; ; i++) {
    try { await call("GET", "/v1/meta"); break; } catch (error) { if (i > 60) throw error; await wait(500); }
  }
  const turn = await chat("lmstudio", "çalış");
  check("a bot's tools", results.length === steps.length && results[3].includes("tırnak") && results[4].includes("not.txt") && results[5].includes("denied"), `${results.join("\n")}\n${turn.status} ${turn.body.slice(0, 4000)}`);
  check("the file it wrote", (() => { try { return readFileSync(join(project, "not.txt"), "utf8") === `${text}\n`; } catch { return false; } })(), "other content");
  const journal = await call("GET", "/v1/chat/conversations/smoke-lmstudio/items");
  check("the chat's journal", journal.status === 200 && journal.body.includes("bitti"), `${journal.status} ${journal.body.slice(0, 1000)}`);
  // The one route that only looks at a folder; every other one asks the same rule.
  const opens = async (dir) => !(await call("GET", `/v1/project-git-status?repo_path=${encodeURIComponent(dir)}`)).body.includes("outside allowed roots");
  const folders = { home: [home, false], hidden: [join(home, ".gizli"), false], Library: [join(home, "Library"), false], "the gateway's data": [data, false], project: [project, true], work: [own[0], true], workers: [own[1], true], chats: [own[2], true] };
  for (const dir of outside) folders[dir] = [dir, true];
  if (windows) for (const dir of [...drives, "C:\\Windows", "C:\\Program Files", "C:\\Users\\Public"]) folders[dir] = [dir, false];
  const wrong = [];
  for (const [name, [dir, open]] of Object.entries(folders)) if ((await opens(dir)) !== open) wrong.push(`${name}: want ${open ? "open" : "closed"}`);
  check("home itself and its hidden folders are closed, the bots' own are open", !wrong.length, wrong.join("\n"));
  const scratch = await chat("lmstudio", "çalış", null, "smoke-scratch");
  check("a chat without a folder works", scratch.status === 200 && scratch.body.includes("bitti"), `${scratch.status} ${scratch.body.slice(0, 1500)}`);
  for (const [i, dir] of outside.entries()) {
    const reply = await chat("lmstudio", "çalış", dir, `smoke-outside-${i}`);
    check(`a bot works in ${dir}`, reply.body.includes("bitti") && existsSync(join(dir, "not.txt")), `${reply.status} ${reply.body.slice(0, 1500)}`);
  }
  // The app's "Tanı paketi" runs the gateway's own program with an environment like this one.
  const kept = Object.fromEntries(["PATH", "PATHEXT", "SystemRoot", "SystemDrive", "ComSpec", "USERPROFILE", "USERNAME", "LOCALAPPDATA", "APPDATA", "TEMP", "TMP"].flatMap((name) => process.env[name] ? [[name, process.env[name]]] : []));
  let report = "";
  try { report = execFileSync(resolve(binary), ["diagnose", "-packaged", "-app-version", "1.2.3", "-gateway", base, "-backend", "http://127.0.0.1:1"], { env: { ...kept, HOME: home }, encoding: "utf8", timeout: 60_000, windowsHide: true }); } catch (error) { report = String(error); }
  check("the diagnostics file", report.includes("uygulama: 1.2.3") && (process.platform === "linux" || /sistem: \w+ \d+\./.test(report)) && /boş alan: [\d.]+ GB/.test(report) && report.includes("backend: cevap vermiyor"), report);
  if (flags.includes("--clis")) {
    for (const brand of ["claude", "codex", "antigravity"]) {
      const start = await call("POST", "/v1/accounts/login", { account_id: `${brand}-1`, brand });
      const id = JSON.parse(start.body).session_id;
      await wait(8000);
      console.log(`login ${brand}`, clean((await call("GET", `/v1/accounts/login/${id}`)).body));
      await call("POST", `/v1/accounts/login/${id}/cancel`, {});
    }
    execFileSync("git", ["init", "-q", project]); // codex wants a repository
    // Longer than a Windows command line may be.
    for (const brand of ["claude", "codex", "antigravity"]) {
      try { console.log(`chat ${brand}`, clean((await chat(brand, `selam "a" %PATH%\n${"uzun ".repeat(9000)}`)).body.slice(-1500))); } catch (error) { console.log(`chat ${brand}`, String(error)); }
      console.log(`models ${brand}`, clean(JSON.stringify(await call("GET", `/v1/models?brand=${brand}&account_id=${brand}-1`)).slice(0, 400)));
    }
  }
} catch (error) {
  check("the gateway answers", false, error);
} finally {
  if (failed || flags.length) console.log(`--- gateway log\n${clean(log)}`);
  gateway.kill();
  model.close();
  await wait(500);
  for (const dir of outside) try { rmSync(dir, { recursive: true, force: true }); } catch { /* still in use */ }
  try { rmSync(home, { recursive: true, force: true }); } catch { /* still in use on Windows */ }
}
process.exit(failed ? 1 : 0);
