// Command gateway is Amadeus's routing/failover core. See ../../SCOPE.md.
package main

import (
	"amadeus/internal/systemresources"
	"amadeus/internal/turnregistry"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"amadeus/internal/accountauth"
	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/bridgeauth"
	"amadeus/internal/centersync"
	"amadeus/internal/cliexec"
	"amadeus/internal/clipath"
	"amadeus/internal/diagnose"
	"amadeus/internal/envfilter"
	"amadeus/internal/environment"
	"amadeus/internal/harness"
	"amadeus/internal/providerusage"
	"amadeus/internal/secretenv"
	// The harness has its own approval package (live tool permissions,
	// Amadeus#20); internal/memory/approval below is the older vault-write
	// queue. Two different questions, two different packages.
	harnessapproval "amadeus/internal/harness/approval"
	"amadeus/internal/harness/checkpoint"
	"amadeus/internal/harness/conversation"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/history"
	harnesshooks "amadeus/internal/harness/hooks"
	"amadeus/internal/harness/mediastore"
	harnessmemory "amadeus/internal/harness/memory"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/provider/ollama"
	"amadeus/internal/harness/requestlog"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sandbox"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/harness/workflow"
	"amadeus/internal/httpapi"
	"amadeus/internal/knowledgegraph"
	"amadeus/internal/mcpexec"
	"amadeus/internal/memory/approval"
	"amadeus/internal/memory/notes"
	"amadeus/internal/memory/vaultread"
	"amadeus/internal/memory/vaultsync"
	"amadeus/internal/modelcatalog"
	"amadeus/internal/receipt"
	"amadeus/internal/roles"
	"amadeus/internal/router"
	"amadeus/internal/skills"
	"amadeus/internal/sourceembedding"
	"amadeus/internal/sourcesummary"
	"amadeus/internal/storageguard"
	"amadeus/internal/taskmodels"
	"amadeus/internal/taskrunner"
	"amadeus/internal/vaultconfig"
	"amadeus/internal/vaultsearch"
	"amadeus/internal/winpath"
)

const (
	// Ten seconds is long enough for normal clients while bounding slow-header connections.
	serverReadHeaderTimeout = 10 * time.Second
	// Two minutes reclaims idle keep-alives without limiting active SSE streams.
	serverIdleTimeout = 2 * time.Minute
	// 64 KiB comfortably fits this API's auth and CORS headers while bounding header memory.
	serverMaxHeaderBytes = 64 << 10
	// Thirty seconds gives in-flight requests time to finish before systemd's stop deadline.
	serverShutdownTimeout = 30 * time.Second
	// A cancelled task gets a detached 10-second backend report window.
	taskRunnerStopTimeout = 11 * time.Second
	noBrowserOrigins      = "none"
)

var bashSandboxProtect stringList

func main() {
	// The Linux cage starts this program as its launcher; nothing may run before.
	sandbox.RunHelper(os.Args)

	// The Workflow tool's script runs in this: an interpreter talking over
	// stdin and stdout, started with an empty environment. Before anything
	// else, so it loads nothing and never re-execs.
	if len(os.Args) > 1 && os.Args[1] == workflow.Command {
		os.Exit(workflow.ChildMain(os.Args[2:], os.Stdin, os.Stdout))
	}

	if len(os.Args) > 1 && os.Args[1] == "mcp-exec" {
		if err := mcpexec.Run(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "gateway: MCP command shim failed:", err)
			os.Exit(1)
		}
		return
	}

	// Codex runs this as its MCP headers helper (bridgeauth.HelperKey): it reads
	// a 0600 token file and prints one JSON header object. Like mcp-exec it has
	// no secrets of its own and must not re-exec, so it precedes secretenv.Init.
	if len(os.Args) > 1 && os.Args[1] == bridgeauth.HeadersCommand {
		if err := bridgeauth.RunHeaders(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "gateway: MCP headers helper failed:", err)
			os.Exit(1)
		}
		return
	}

	// The packaged app's "Tanı paketi": it carries no amadeus command, only this
	// program. It has no secrets and must work with every service down.
	if len(os.Args) > 1 && os.Args[1] == "diagnose" {
		if err := diagnose.Command(context.Background(), gatewayVersion(), os.Args[2:], os.Stdout, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "gateway: diagnose failed:", err)
			os.Exit(1)
		}
		return
	}

	// Before flag parsing and before any log line: move the gateway credentials
	// out of the startup environment (see package secretenv). mcp-exec above
	// never needs it: it drops every secret and execs away.
	secretenv.Init(log.Printf)

	addr := flag.String("addr", "127.0.0.1:8080", "listen address")
	accountsPath := flag.String("accounts", "accounts.yaml", "path to accounts.yaml - legacy/fallback source, used only if -accounts-source is unset or unreachable and no cache exists (Amadeus#16)")
	accountsSourceURL := flag.String("accounts-source", "", "dashboard-backend base URL to bootstrap the account roster from (e.g. http://localhost:3100) - takes precedence over -accounts when set (Amadeus#16)")
	accountsCachePath := flag.String("accounts-cache", "accounts.cache.yaml", "path to the crash-safe account roster cache, refreshed on every successful -accounts-source fetch")
	rolesPath := flag.String("roles", "roles.yaml", "path to roles.yaml (optional - role-based routing disabled if missing)")
	agentsPath := flag.String("agents", "agents.yaml", "path to agents.yaml - legacy/fallback source, used only if -agents-source is unset or unreachable and no cache exists (Amadeus#9)")
	agentsSourceURL := flag.String("agents-source", "", "dashboard-backend base URL to bootstrap the agent roster from (e.g. http://localhost:3100) - takes precedence over -agents when set (Amadeus#9)")
	agentsCachePath := flag.String("agents-cache", "agents.cache.yaml", "path to the crash-safe agent roster cache, refreshed on every successful -agents-source fetch")
	receiptDir := flag.String("receipt-dir", "receipts", "directory for JSONL receipt logs")
	attachmentsDir := flag.String("attachments-dir", "attachments", "directory for uploaded chat attachments; unbound files are removed after 24 hours")
	vaultConfigPath := flag.String("vault-config", "vault-config.json", "path to the persisted vault repo config")
	vaultClonePath := flag.String("vault-clone", "vault-clone", "local path for the synced vault git clone")
	vaultIndexDir := flag.String("vault-index", "vault-index", "directory for the vault's semantic search index; built only with a local (loopback) embedding model")
	vaultReadDir := flag.String("vault-read-dir", "", "live vault working tree for agent search and read tools; defaults to -vault-clone")
	approvalLogPath := flag.String("approval-log", "approvals.jsonl", "path to the memory approval queue's JSONL log")
	vaultExcludedPaths := flag.String("vault-excluded-paths", "", "comma-separated path prefixes GET /v1/vault/* never reads (Amadeus#10), e.g. 'Finances/,.secrets/'")
	syncIntervalMin := flag.Int("vault-sync-interval-min", 5, "minutes between vault git pulls")
	worktreeBaseDir := flag.String("worktree-base-dir", "work", "directory new loop-task worktrees (Amadeus#8, POST /v1/orchestrate) are created under - persistent, never cleaned up automatically")
	skillsSourceURL := flag.String("skills-source", "", "dashboard-backend base URL to bootstrap the skill roster from (e.g. http://localhost:3100) - same relationship -agents-source has to agents (Amadeus#13)")
	skillsCachePath := flag.String("skills-cache", "skills.cache.yaml", "path to the crash-safe skill roster cache, refreshed on every successful -skills-source fetch")
	skillsBaseDir := flag.String("skills-dir", "skills", "directory a skill's real content (cloned repo, SKILL.md, mcp-config.json) is materialized under (Amadeus#13, internal/skills.Materialize)")
	accountsConfigBaseDir := flag.String("accounts-config-base-dir", "accounts", "base directory each new account's isolated config dir (CLAUDE_CONFIG_DIR/CODEX_HOME) is created under, as <base>/<account_id> (Amadeus#16 login flow)")
	userProfilePath := flag.String("user-profile", "user-profile.json", "path to the persisted Amadeus user profile")
	chatJournalFlag := flag.Bool("chat-journal", false, "shadow-write chat transcripts to a separate SQLite journal and serve GET /v1/chat/conversations/{id}/items|events (also enabled by AMADEUS_CHAT_JOURNAL=1); off by default, and while off nothing is written and behaviour is unchanged")
	cliAutoUpdateFlag := flag.Bool("cli-auto-update", true, "keep the claude and codex CLIs up to date through npm so new models appear (also turned off by AMADEUS_CLI_AUTO_UPDATE=0); only npm global installs the user can write are touched, a release younger than 24 hours waits, and nothing is installed while a chat turn runs")
	chatAutoResumeFlag := flag.Bool("chat-auto-resume", false, "let this gateway itself resume a chat when its usage limit resets, with no app open (also enabled by AMADEUS_CHAT_AUTO_RESUME=1); for a server's gateway only, off by default, and while off nothing is read or written")
	chatWakeupFlag := flag.Bool("chat-wakeup", true, "give every turn of the main chat ScheduleWakeup (H7.2c): the model asks to be woken in the same chat in 1 minute to 24 hours with a note to itself; the first of a chain shows the user a card, a wakeup turn may wake itself again without one up to 5 in a row until the user writes. Also enabled by AMADEUS_CHAT_WAKEUP=1. Works on a Mac's gateway too (a wakeup runs only while the app is open; one up to an hour late still runs once, a later one is reported as missed) and apart from -chat-auto-resume. On by default; with -chat-wakeup=false nothing is read or written, and the tool list and the request bytes are unchanged")
	memoryReviewFlag := flag.Bool("memory-review", true, "H4.2a: once a main chat on a Claude or Codex subscription or a local Ollama model has had 10 new messages and been quiet for 3 minutes, a small model reads the tail of the conversation and the gateway applies at most 3 small, checked changes to the memory files; each is logged apart and can be undone in the app (Memory page, \"Kendini geliştirme\" switch, also on by default). On by default; AMADEUS_MEMORY_REVIEW=0 or -memory-review=false turns the whole feature off: no route, no hook, nothing read or written. Its files are under <harness-dir>/memory-review")
	chatJournalPath := flag.String("chat-journal-path", "", "path of the chat journal database; empty means <harness-dir>/chat-journal.db")
	harnessDir := flag.String("harness-dir", "harness", "directory the native engine keeps its own state in (Amadeus#20): conversations/, history.db, memory/, spill/, checkpoints/, media/, allowlist.json, approvals.jsonl and pending/ - empty disables the /v1/harness endpoints")
	roomMaxTurns := flag.Int("room-max-turns", room.DefaultMaxTurns, "cap on turns a single Amadeus#21 room may take before it auto-closes budget_exceeded; 0 (default) means no cap. A hard turn count, not a soft threshold")
	roomMaxCostUSD := flag.Float64("room-max-cost-usd", room.DefaultMaxCostUSD, "cap on a single Amadeus#21 room's total measured cost in USD before it auto-closes budget_exceeded; 0 (default) means no cap. Accounts that report no cost (e.g. local Ollama) never count against it")
	goalMaxTurns := flag.Int("goal-max-turns", room.DefaultGoalMaxTurns, "a chat goal's cap on automatic turns when the model asks for none (H7.1a); at most -goal-max-turns-ceiling")
	goalMaxTurnsCeiling := flag.Int("goal-max-turns-ceiling", room.DefaultGoalMaxTurnsCeiling, "the highest turn cap a chat goal may get, from the model (with the user's approval) or the user (H7.1a)")
	goalContinue := flag.Bool("goal-continue", true, "carry a chat's active goal on with automatic turns once its turn ends, the app open or not (H7.1b); off, turns are still counted toward goals and nothing goes on by itself")
	goalBridgeContinue := flag.Bool("goal-bridge-continue", true, "with -goal-continue, carry a Claude bridge chat's active goal on too (H7.1d-2; a Codex bridge chat's never); off, a bridge chat's turns are still counted toward its goal and nothing goes on by itself")
	workerWorktreeDir := flag.String("worker-worktree-dir", "", "directory worker worktrees (-worker-worktrees) are made in; empty: AMADEUS_WORKER_WORKTREE_DIR, else -worktree-base-dir/workers. Must lie outside the repository the inviting agent works in (an invite whose directory would be inside it is refused)")
	workerWorktrees := flag.Bool("worker-worktrees", false, "let InviteAgent take isolation:\"worktree\" (H6.2a): the invited agent then works in its own git worktree and branch under -worktree-base-dir/workers, outside the repository, and the inviting agent merges the branch itself (the gateway never merges). Also enabled by AMADEUS_WORKER_WORKTREES=1. Off (default): no isolation parameter, and every tool, description and turn is exactly as before. Worktrees are not removed automatically. Fixed for the gateway's lifetime")
	taskTools := flag.Bool("task-tools", false, "give the native main chat the task list tools (TaskCreate, TaskGet, TaskList, TaskUpdate, kept in rooms.db) instead of TodoWrite (H2.9f); off (default), TodoWrite as before and nothing else changes. Fixed for the gateway's lifetime, so a chat's tool list stays the same between turns; bridge chats are not affected")
	sharedTasks := flag.Bool("shared-tasks", false, "make the main chat's task board shared with the workers it invites (H6.2c): the chat (native and bridge) gets TaskCreate, TaskGet, TaskList and TaskUpdate next to TodoWrite, InviteAgent takes task_ids to hand tasks to the worker it invites, and that worker (chat sub-agent rooms only) gets TaskList, TaskGet and TaskUpdate for its own tasks. Also enabled by AMADEUS_SHARED_TASKS=1. Off (default): every tool, description and turn is exactly as before. Fixed for the gateway's lifetime")
	exploreWeb := flag.Bool("explore-web", false, "give Explore a where=web option (H3.5a): an internet search done by a Claude CLI worker (a Claude subscription account is required; no API key, no search service key) whose only built-in tool is the CLI's own WebSearch, which runs outside Amadeus's approval gate, plus Amadeus's WebFetch, in an empty throwaway directory. The question is masked and local paths in it are cut to the file name before it leaves the machine; the sources it returns are claims, checked only for shape. Needs -explore. Also enabled by AMADEUS_EXPLORE_WEB=1. Off (default): Explore's schema, description and behavior are exactly as before. Fixed for the gateway's lifetime")
	explore := flag.Bool("explore", false, "give the main chat (native, Claude and Codex bridge) the Explore tool (H6.3a): a read-only project search done by a sub-agent with clean context, whose model the gateway picks from a fixed table (Claude haiku, sonnet for thorough searches, then a local model; never Codex or a remote account) and whose findings it checks against the files before returning at most 8 KiB of JSON. Also enabled by AMADEUS_EXPLORE=1. Off (default): every tool, description and turn is exactly as before. Fixed for the gateway's lifetime")
	workflowFlag := flag.Bool("workflow", false, "give the main chat (native, Claude and Codex bridge) the Workflow tool (H7.4a): a short JavaScript program the model writes, run in a child process with no file or network access, that calls Read, Grep, Glob and CodeGraph itself and returns only its answer; its calls never open an approval card. Also enabled by AMADEUS_WORKFLOW=1. Off (default): every tool, description and turn is exactly as before. Fixed for the gateway's lifetime")
	pluginRequest := flag.Bool("plugin-request", pluginRequestDefault, "give the main chat's Claude bridge and native turns RequestPluginInstall (H8.2-4): the model may suggest a plugin by its https git address; it can install nothing, it only opens a card in the chat (every approval mode, no rule or grant answers it) and the user inspects and installs from the app. The gateway reads the installed plugins from the dashboard backend and never fetches the address. Also enabled by AMADEUS_PLUGIN_REQUEST=1. Needs the dashboard address. Off by default; off, the tool list, the CLI argument line and the request body are unchanged. Codex, group rooms, sub-agents, queued and scheduled turns, the raw /v1/mcp endpoint and amadeus chat never have it")
	lspFlag := flag.Bool("lsp", false, "give the main chat (native, Claude and Codex bridge) the LSP tool (H8.4a): definition, references and diagnostics from a language server (gopls for Go, typescript-language-server for TypeScript and JavaScript) installed in -lsp-dir by deploy/local/install-lsp.sh. The servers run in a cage whatever -bash-sandbox says: no network, writes only in their own cache directory, the hidden home directories and the protected paths closed; without a cage (not macOS) the tool does not run. Also enabled by AMADEUS_LSP=1. Off (default): every tool, description and turn is exactly as before. Fixed for the gateway's lifetime")
	lspAfterEditFlag := flag.Bool("lsp-after-edit", false, "after a successful Edit or Write of a Go, TypeScript or JavaScript file, add the file's errors (only that file, only errors) to the tool's result when the language server of its project is already warm and answers within 4 seconds (H8.4b). A cold server is never waited for: it is warmed in the background and the edit's result stays as it was. Needs -lsp (without it this does nothing). Also AMADEUS_LSP_AFTER_EDIT=1. Off (default): every result is exactly as before. Fixed for the gateway's lifetime")
	lspDirFlag := flag.String("lsp-dir", "", "the managed directory of the language servers (H8.4a): manifest.json with absolute program paths, the programs, and cache/ (2 GiB at most). Nothing is looked up on PATH or in a project. Also AMADEUS_LSP_DIR. Default ~/.amadeus/lsp")
	browserFlag := flag.Bool("browser", false, "give the main chat (native, Claude and Codex bridge) the Browser tool (H9.1a): a headless Chromium installed in -browser-dir by deploy/local/install-browser.sh opens web pages, reads them, scrolls and takes screenshots; BrowserAct clicks, types, uploads and downloads with the person's card (H9.1b), and logins the person had remembered are used by the bots they allow (H9.1d). It runs in a cage whatever -bash-sandbox says: the person's files are closed, writes only in its own temporary directory, the network only through the gateway's proxy, which refuses private addresses. Each chat has its own page and cookies (4 at most, closed after 10 idle minutes). Also enabled by AMADEUS_BROWSER=1. Off (default): every tool list is as before")
	computerFlag := flag.Bool("computer", false, "macOS: let the bots the person chooses in the settings look at and use apps of this Mac (H9.1g): Computer reads one window of one allowed app, ComputerAct presses and writes in it with the person's card where it matters. CuaDriver (installed by the person, holding the macOS permissions) does it in a copy of its own with no telemetry; browsers, terminals, password managers, System Settings, WhatsApp and Amadeus are always closed. Also enabled by AMADEUS_COMPUTER=1. Off (default): every tool list is as before")
	computerDirFlag := flag.String("computer-dir", "", "the managed directory of the Computer tools: rules.json and the driver's own files. Also AMADEUS_COMPUTER_DIR. Default ~/.amadeus/computer")
	browserDirFlag := flag.String("browser-dir", "", "the managed directory of the browser (H9.1a): manifest.json with its absolute path, the program, and cache/ (emptied when the browser closes). Also AMADEUS_BROWSER_DIR. Default ~/.amadeus/browser")
	claudeImportFlag := flag.Bool("claude-import", false, "let the app continue a chat started with Claude Code in the terminal (H8.5a): GET /v1/claude-sessions lists the terminal's chats and POST /v1/claude-sessions/{id}/import copies one, under a new uuid, into a Claude account's config directory so its next turn resumes it; the terminal's file is only read. The routes and the chat.claude_import capability exist only with it. It also offers GET/POST /v1/chat/account-move (H8.5b), which copies a limited Claude chat's session file to another Claude account, under the same id, and binds the chat there (capability chat.account_move). Also AMADEUS_CLAUDE_IMPORT=1. Off by default")
	claudeImportDirFlag := flag.String("claude-import-dir", "", "the folder the terminal's Claude Code chats are read from (H8.5a): the project folders with <uuid>.jsonl files. Also AMADEUS_CLAUDE_IMPORT_DIR. Default ~/.claude/projects")
	cronTools := flag.Bool("cron-tools", cronToolsDefault, "give every turn of the main chat the cron tools: CronList (the user's scheduled automations, read-only, H7.2a) and CronCreate / CronDelete (H7.2b: CronCreate sets up a scheduled automation after the user's card, in every approval mode, with no standing permission left; CronDelete removes one that same chat made). Needs the dashboard address. On by default; -cron-tools=false turns it off. Fixed for the gateway's lifetime, so a chat's tool list stays the same between turns (where nobody reads, the writing tools refuse); sub-agents, group rooms, automation runs and the other sessions never have them. A rule runs where it was made: on this Mac while the app is open (-tasks-runner-kind desktop) or on the server")
	notifyUser := flag.Bool("notify-user", true, "give the main chat (native, Claude and Codex bridge; the gateway's own goal and resume turns too) the NotifyUser tool: a short notice to the person that does not end the turn, kept as a user_notice event and journal item (H7.3a); its sub-agents get it too, kept in their own session log (H7.3e-1a), a group chat's participants, whose notices are messages of the room (H7.3e-2a), and so does an automation's run the backend allows (a native single run, a loop's room), whose notices the tasks backend keeps in its result chat (H7.3e-3b); false, the tool is listed nowhere. Fixed for the gateway's lifetime, so a chat's tool list stays the same between turns")
	sendFile := flag.Bool("send-file", true, "give the main chat (native, Claude and Codex bridge; the gateway's own goal and resume turns too) the SendFileToUser tool: finished files handed to the person in the chat, copied into the attachment store and kept as a user_file event and journal item (H7.3c-1); its sub-agents get it too, kept in their own session log (H7.3e-1a), and a group chat's participants, as messages of the room, where what would ask is refused (H7.3e-2a); a file outside the chat's folder, one that looks like a secret and one that holds a private key ask every time; .env files and SSH private key files (id_rsa and the like) are never sent; what was sent goes with its chat, 90 days after it was last opened, or when the sent files together pass 2 GiB; false, the tool is listed nowhere. Fixed for the gateway's lifetime, so a chat's tool list stays the same between turns")
	artifact := flag.Bool("artifact", true, "give the main chat (native, Claude and Codex bridge; the gateway's own goal and resume turns too) the Artifact tool: a one-file HTML page the model made, shown to the person in the chat and updated in place, kept in the attachment store and as a user_artifact event and journal item (H7.3d-1); its sub-agents get it too, kept in their own session log (H7.3e-1a), and a group chat's participants, as messages of the room (H7.3e-2a); nothing is published outside the person's devices; a page from a file goes by -send-file's rules, and one that holds a private key asks every time; versions go with their chat, 90 days after any of them was last opened, or when the sent files together pass 2 GiB; false, the tool is listed nowhere. Fixed for the gateway's lifetime, so a chat's tool list stays the same between turns")
	mcpResources := flag.Bool("mcp-resources", mcpResourcesDefault, "give a turn whose agent has an MCP connector assigned ListMcpResourcesTool and ReadMcpResourceTool (H8.3): the model lists and reads the resources the connectors' servers offer, on the sessions the turn already opened (no new connection; a server that did not declare resources is never asked). A listing asks nothing; a read goes through the connector's mcp_policy (the fixed tool name resources/read), the same approval card and audit record as a tool call. Also enabled by AMADEUS_MCP_RESOURCES=1. Off by default; off, the tool list, the CLI argument line and behavior are unchanged. Claude and Codex bridge turns that mediate their connectors and the native main chat have it; plan mode, search workers, rooms without mediation, the raw /v1/mcp endpoint and amadeus chat do not")
	toolSearch := flag.String("tool-search", string(engine.ToolSearchAuto), "when the native main chat keeps its external MCP tools' schemas off the tool list and offers ToolSearch and CallTool instead (H2.9d): auto (default) once there are at least 10 external tools or their schemas reach 12000 characters, on whenever there is one, off never (every schema on every request, as before). Decided from a chat's tool set alone, so its tool list stays the same between turns; bridge chats are not affected")
	shortTools := flag.Bool("short-tools", true, "in the native engine, give a model with a context window of at most 65536 tokens the tools with short descriptions (H3.3): the same tools and parameters, less to read before its first word; false sends every description whole")
	ollamaNumCtx := flag.Int("ollama-num-ctx", 0, "context length (num_ctx) every native Ollama request asks the server to load the model with (K1); 0 (default) is automatic: min(the model's own context length from /api/show, 32768), 16384 when that cannot be read. Otherwise at least 2048, cut to the model's own length. A chat keeps the value its first request used for as long as it runs (Ollama reloads a model whenever num_ctx changes); a changed compaction model setting reaches new chats. The compaction model's stated window is used for that model instead")
	goalTokenBudgetCeiling := flag.Int64("goal-token-budget-ceiling", 0, "the highest token budget a chat goal may get, and the budget of a goal asked for without one (H7.1a); 0 (default) means no ceiling, and goals may then run without a token budget")
	mcpMediationCanaryAgents := flag.String("mcp-mediation-canary-agents", "", "comma-separated agent IDs allowed to use OA-02 external MCP mediation (Claude-brand chat-approval/Room turns only, never Codex); * means every agent - empty disables it for everyone, the safe default while this rolls out one canary agent at a time")
	tasksVerificationPolicy := flag.String("tasks-verification-policy", "", "administrator-owned JSON verification policy outside the task workspace; empty disables automatic checks")
	graphifyCommand := flag.String("graphify-command", "", "absolute Graphify executable used to build and refresh each server task workdir; empty disables task-local graphs")
	tasksSourceURL := flag.String("tasks-source", "", "dashboard-backend base URL whose tasks this gateway claims for the selected runner kind - empty disables the task runner")
	runnerKind := flag.String("tasks-runner-kind", taskrunner.RunnerServer, "task runner kind: server or desktop")
	runnerLabel := flag.String("runner-label", defaultRunnerLabel(), "human-readable name recorded on tasks claimed by this runner")
	taskMaxWallTime := flag.Duration("task-max-wall-time", taskrunner.DefaultTaskMaxWallTime, "maximum wall time for a task, including approval waits (positive duration)")
	tasksPollInterval := flag.Duration("tasks-poll-interval", taskrunner.DefaultPollInterval, "delay before polling the tasks backend again when no supported task was claimed")
	secretsDir := flag.String("secrets-dir", ".secrets", "directory accounts.Account.secret_ref names a file in (Amadeus#20) - API keys and OAuth tokens are read from here at use time, never stored in the account table")
	allowInsecure := flag.Bool("allow-insecure", false, "allow missing auth and unrestricted workdir/origin access for loopback-only development")
	allowedWorkdirRoots := flag.String("allowed-workdir-roots", "", "comma-separated absolute directory roots accepted by harness and MCP workdir parameters; sandboxed commands may write in them too, except in a root that holds another one of the list (\"~/Documents,~\": work anywhere under home, write freely only in Documents). On Windows \"*:\\\" stands for the ordinary folders of every drive. The first is the task runner's default directory")
	allowedProjectRoots := flag.String("allowed-project-roots", "", "comma-separated absolute directory roots a project's repo_path must already live under, or that a project clone (Amadeus#27 6d-2) may be created under - empty means every project's repo_path is trusted as-is, today's behaviour, and cloning is refused rather than picking an unbounded location")
	allowedOrigins := flag.String("allowed-origins", "", "comma-separated browser origins allowed to read gateway responses; use 'none' when no browser client exists")
	tlsCert := flag.String("tls-cert", "", "path to the TLS certificate (must be used with -tls-key)")
	tlsKey := flag.String("tls-key", "", "path to the TLS private key (must be used with -tls-cert)")
	behindTLSProxy := flag.Bool("behind-tls-proxy", false, "declare that a TLS-terminating proxy reaches this loopback listener")
	centerURL := flag.String("center-url", "", "dashboard-backend base URL this gateway registers itself with as a çalışma ortamı and heartbeats (Amadeus#27 6a-1) - empty disables registration; token from AMADEUS_CENTER_TOKEN, falling back to AMADEUS_TASKS_TOKEN")
	environmentID := flag.String("environment-id", "", "stable id of this environment at the centre, 1-64 chars of [a-z0-9-] (required with -center-url)")
	environmentName := flag.String("environment-name", defaultRunnerLabel(), "human-readable name of this environment at the centre")
	environmentKind := flag.String("environment-kind", "pc", "what this environment is at the centre: vps or pc")
	bashEnvFlag := flag.String("bash-env", "", "which of the gateway's environment variables the Bash tool's commands see (also AMADEUS_BASH_ENV): scrub (default) removes ONLY the gateway's own credentials (AMADEUS_*TOKEN/SECRET/PASSWORD/KEY and the like); your session variables still reach the commands, including OPENAI_API_KEY, GITHUB_TOKEN, proxy credentials and tokens inside NPM_CONFIG_*. allowlist passes only a fixed list of names plus -bash-env-allow (and still drops NPM_CONFIG_* tokens and GOPROXY values with credentials). inherit passes everything (the old behaviour)")
	bashEnvAllowFlag := flag.String("bash-env-allow", "", "comma-separated variable names -bash-env=allowlist passes through on top of its list (also AMADEUS_BASH_ENV_ALLOW); plain names only, never a gateway credential")
	bashSandboxFlag := flag.String("bash-sandbox", "", "run the Bash tool's commands inside a macOS Seatbelt cage (also AMADEUS_BASH_SANDBOX): off (default) changes nothing; auto uses the cage when it can be built and otherwise runs commands WITHOUT it, with a startup warning and an unavailable mark on every command; strict refuses to run a command when the cage cannot be built. The cage limits writes to the session's folders, the allowed workdir roots, temp directories and build caches (never .git/hooks, .git/config, agent configs, shell rc files or the harness state), and hides secret files and the harness databases from reads. The network is not restricted. Linux is not supported yet (always unavailable)")
	flag.Var(&bashSandboxProtect, "bash-sandbox-protect", "with -bash-sandbox: a file or directory the cage never lets a command write, even under a folder it may write in (repeatable; each use is ONE path, taken whole, so a path containing a colon can only be given this way. The environment variable AMADEUS_BASH_SANDBOX_PROTECT is colon separated: /a:/b, and cannot carry a path with a colon in it. A symlink protects its target, a path that does not exist yet cannot be created later, a directory covers everything under it). Name what the NEXT start runs outside the cage: the launcher scripts, a backend build. The gateway's own configuration and stores (the path flags), its executable's directory and its private temp directory are protected without it. When the chat's folder is Amadeus's own repository, the cage is NOT full protection: everything not named here is writable source")
	bashSandboxKeychainFlag := flag.String("bash-sandbox-keychain", "", "with -bash-sandbox: deny (default) hides the login keychain from commands; allow leaves it reachable (also AMADEUS_BASH_SANDBOX_KEYCHAIN)")
	flag.Parse()
	bashEnvMode, bashEnvExtra, err := resolveBashEnv(*bashEnvFlag, *bashEnvAllowFlag, os.Getenv)
	if err != nil {
		log.Fatalf("gateway: %v", err)
	}
	envfilter.Configure(bashEnvMode, bashEnvExtra)
	log.Print(bashEnvStartupLine(bashEnvMode, bashEnvExtra))
	bashSandboxCfg, err := resolveBashSandbox(*bashSandboxFlag, *bashSandboxKeychainFlag, os.Getenv)
	if err != nil {
		log.Fatalf("gateway: %v", err)
	}
	// The mode is a setting now (H5.2e): the saved one wins over the flag, the
	// flag over off, and the probe runs in every mode so a switch from off to
	// auto needs no restart. The setting lives in the harness state directory.
	settingFile, auditFile := "", ""
	if *harnessDir != "" {
		settingFile = filepath.Join(*harnessDir, sandbox.SettingFileName)
		auditFile = filepath.Join(*harnessDir, "approvals.jsonl")
	}
	bashSandboxSettings, err := startBashSandboxSetting(bashSandboxCfg, *bashSandboxFlag != "" || os.Getenv(bashSandboxEnv) != "",
		settingFile, auditFile, bashEnvMode, log.Printf)
	if err != nil {
		log.Fatalf("gateway: %v", err)
	}
	networkFile := ""
	if *harnessDir != "" {
		networkFile = filepath.Join(*harnessDir, sandbox.NetworkSettingFileName)
	}
	bashSandboxSettings.startNetwork(networkFile, log.Printf)
	if line := bashSandboxStartupLine(); line != "" {
		log.Print(line)
	}
	// The private scratch directory exists in every mode, off included: the
	// bridge's configuration lives there either way (H5.2b review 2).
	cleanupTemp, err := setupPrivateTemp(sandbox.Current())
	if err != nil {
		log.Fatalf("gateway: %v", err)
	}
	defer cleanupTemp()
	// The gateway's own paths, closed to commands. Set in every mode: the mode
	// can change while the gateway runs, and the setting file must already be
	// closed when it does. Counts only: paths stay off the log, and nothing is
	// logged while the cage is off.
	exe, _ := os.Executable()
	cwd, _ := os.Getwd()
	prot := gatewayProtection(flag.CommandLine, bashSandboxProtect, os.Getenv, exe, cwd)
	sandbox.SetProtection(prot)
	bridgeauth.SetLegacyAllowed(legacyBridgeRouteAllowed)
	clipath.Refresh()
	if sandbox.Current().Mode != sandbox.Off {
		log.Printf("gateway: bash sandbox: %d gateway paths closed to writes, %d to reads too", len(prot.Write), len(prot.All))
	}
	if *taskMaxWallTime <= 0 {
		log.Fatal("task-max-wall-time pozitif olmalı")
	}
	goalLimits := room.GoalLimits{DefaultMaxTurns: *goalMaxTurns, MaxTurnsCeiling: *goalMaxTurnsCeiling, TokenBudgetCeiling: *goalTokenBudgetCeiling}
	if err := goalLimits.Validate(); err != nil {
		log.Fatalf("gateway: hedef sınırları (-goal-*): %v", err)
	}
	toolSearchMode, err := engine.ParseToolSearchMode(*toolSearch)
	if err != nil {
		log.Fatalf("gateway: -tool-search: %v", err)
	}
	if err := ollama.ValidNumCtx(*ollamaNumCtx); err != nil {
		log.Fatalf("gateway: -ollama-num-ctx: %v", err)
	}
	userProfileStore := agents.NewUserProfileStore(*userProfilePath)
	resolvedWorktreeBaseDir, err := taskrunner.ResolveWorktreeBaseDir(*worktreeBaseDir)
	if err != nil {
		log.Fatalf("gateway: worktree kökü çözümlenemedi: %v", err)
	}
	*worktreeBaseDir = resolvedWorktreeBaseDir

	security, err := validateSecurityConfig(
		os.Getenv(envfilter.EnvGatewayToken),
		*allowedWorkdirRoots,
		*allowedProjectRoots,
		*allowedOrigins,
		*addr,
		*tlsCert,
		*tlsKey,
		*behindTLSProxy,
		*allowInsecure,
	)
	if err != nil {
		log.Fatalf("gateway: %v", err)
	}
	if err := validateTasksSourceURL(*tasksSourceURL); err != nil {
		log.Fatalf("gateway: %v", err)
	}
	if *allowInsecure && security.bearerToken == "" {
		log.Printf("gateway: AMADEUS_GATEWAY_TOKEN not set - HTTP API auth is DISABLED (-allow-insecure)")
	}
	dashboardToken := os.Getenv(envfilter.EnvTasksToken)
	projectInstructionsSource := strings.TrimSpace(*agentsSourceURL)
	if projectInstructionsSource == "" {
		projectInstructionsSource = strings.TrimSpace(*accountsSourceURL)
	}

	// pool is never nil past this point (Amadeus#16, same reasoning as
	// agentTable in Amadeus#9): even with no accounts.yaml on disk,
	// POST/PUT/DELETE /v1/accounts must have a live table to write into.
	// Bootstrap resolves -accounts-source (dashboard-backend, the source of
	// truth) -> accounts.cache.yaml (dashboard-backend unreachable) ->
	// -accounts accounts.yaml (legacy) -> empty, in that order - see
	// internal/accounts.Bootstrap's doc comment.
	pool := accounts.Bootstrap(context.Background(), *accountsSourceURL, dashboardToken, *accountsCachePath, *accountsPath, log.Printf)

	vaultCfgStore := vaultconfig.NewStore(*vaultConfigPath)

	approvalQueue := approval.NewQueue(*approvalLogPath)
	if err := approvalQueue.Load(); err != nil {
		log.Fatalf("gateway: %v", err)
	}

	var routerOpts []router.Option
	if roleTable, err := roles.Load(*rolesPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			log.Printf("gateway: %s not found - role-based routing disabled", *rolesPath)
		} else {
			log.Fatalf("gateway: %v", err)
		}
	} else {
		routerOpts = append(routerOpts, router.WithRoles(roleTable))
		log.Printf("gateway: %d roles loaded from %s", len(roleTable.Roles), *rolesPath)
	}

	// agentTable is never nil past this point (Amadeus#9): even with no
	// agents.yaml on disk, POST/PUT/DELETE /v1/agents must have a live table
	// to write into, not just a read-only empty roster. Bootstrap resolves
	// -agents-source (dashboard-backend, the source of truth) -> agents.cache.yaml
	// (dashboard-backend unreachable) -> -agents agents.yaml (legacy) -> empty,
	// in that order - see internal/agents.Bootstrap's doc comment.
	agentTable := agents.Bootstrap(context.Background(), *agentsSourceURL, dashboardToken, *agentsCachePath, *agentsPath, log.Printf)
	routerOpts = append(routerOpts, router.WithAgents(agentTable))

	// skillTable follows the same source->cache->empty precedence as
	// agentTable (Amadeus#13, internal/skills.Bootstrap) - no legacy static
	// file fallback, skills have never had a hand-authored equivalent of
	// agents.yaml.
	skillTable := skills.Bootstrap(context.Background(), *skillsSourceURL, dashboardToken, *skillsCachePath, log.Printf)
	routerOpts = append(routerOpts, router.WithSkills(skillTable, *skillsBaseDir))
	// Bootstrap only loads the Table into memory - MaterializeAll writes
	// every skill's real content to disk so a gateway restart doesn't leave
	// --plugin-dir/--mcp-config pointing at nothing (Amadeus#13, found
	// dogfooding 2026-08-23).
	skills.MaterializeAll(context.Background(), skillTable, *skillsBaseDir, log.Printf)

	var excludedPaths []string
	if *vaultExcludedPaths != "" {
		excludedPaths = strings.Split(*vaultExcludedPaths, ",")
	}
	vaultAgentReadDir := strings.TrimSpace(*vaultReadDir)
	if vaultAgentReadDir == "" {
		vaultAgentReadDir = *vaultClonePath
	}
	// The person's own choice in the app (H4.4b) goes before the flag. A chosen
	// folder that is gone is not replaced by another: notes would go astray.
	if chosen, err := notes.LoadLocation(httpapi.NotesHistoryDir(*harnessDir)); err != nil {
		log.Printf("gateway: not klasörü seçimi okunamadı, başlatma ayarı kullanılıyor: %v", err)
	} else if chosen != "" {
		vaultAgentReadDir = chosen
	}

	receiptWriter := receipt.NewWriter(*receiptDir)
	// One base dir, every consumer: the CLI executor, codex skill/profile
	// provisioning, the native engine's codex auth.json read and the login
	// flow all derive <base>/<account_id> from this single value (H1).
	routerOpts = append(routerOpts, router.WithAccountsConfigBaseDir(*accountsConfigBaseDir))
	routerOpts = append(routerOpts, router.WithUserProfileStore(userProfileStore))
	projectInstructionsClient := agents.NewProjectInstructionsClient(projectInstructionsSource, dashboardToken)
	routerOpts = append(routerOpts, router.WithProjectInstructions(projectInstructionsClient))
	cliExecutor := cliexec.New(*accountsConfigBaseDir)
	providerUsage := providerusage.New(providerusage.Dependencies{ConfigBaseDir: *accountsConfigBaseDir})
	cliExecutor.Usage = providerUsage
	// A usage limit error says when the account's full window resets (L1).
	routerOpts = append(routerOpts, router.WithUsageWindows(providerUsage.FullWindow))
	r := router.New(pool, cliExecutor, receiptWriter, routerOpts...)
	modelCatalog := modelcatalog.New(modelcatalog.Dependencies{ConfigBaseDir: *accountsConfigBaseDir, SecretsDir: *secretsDir})
	summarySelector := &sourcesummary.Selector{Accounts: pool, Catalog: modelCatalog, Store: userProfileStore}
	sourceSummaries := sourcesummary.New(projectInstructionsClient, summarySelector, r)
	embeddingSelector := &sourceembedding.Selector{Accounts: pool, Catalog: modelCatalog, Store: userProfileStore}
	sourceEmbeddings := sourceembedding.New(projectInstructionsClient, embeddingSelector, sourceembedding.NewOllamaClient(nil))
	projectInstructionsClient.SetSourceQueryEmbedder(sourceEmbeddings)
	vaultSearch := vaultsearch.New(embeddingSelector, sourceembedding.NewOllamaClient(vaultsearch.NewLocalClient()), *vaultIndexDir)
	var workspaceGraph *knowledgegraph.Manager
	if strings.TrimSpace(*graphifyCommand) != "" {
		workspaceGraph, err = knowledgegraph.New(*graphifyCommand)
		if err != nil {
			log.Fatalf("gateway: %v", err)
		}
	}
	syncer := vaultsync.New(*vaultClonePath, vaultCfgStore, time.Duration(*syncIntervalMin)*time.Minute)
	mem := &httpapi.MemoryDeps{
		Queue:          approvalQueue,
		VaultClonePath: *vaultClonePath,
		VaultReader:    vaultread.New(vaultAgentReadDir, excludedPaths),
		Syncer:         syncer,
	}
	// H4.4a: one folder. The lists, the approved writes and the agents all use
	// the one the agents read.
	mem.NotesHistory = httpapi.NotesHistoryDir(*harnessDir)
	mem.NotesClosed = []string{*harnessDir, *secretsDir, *accountsConfigBaseDir}
	mem.Notes = notes.New(mem.VaultReader, mem.NotesHistory)
	skillsDeps := &httpapi.SkillsDeps{Table: skillTable, BaseDir: *skillsBaseDir}
	accountAuth := &httpapi.AccountAuthDeps{Jobs: accountauth.NewJobTable(accountauth.RealCommand, 0), ConfigBaseDir: *accountsConfigBaseDir}
	harnessDeps := buildHarnessDeps(*harnessDir, *secretsDir, *accountsConfigBaseDir, projectInstructionsSource, dashboardToken, projectInstructionsClient, pool, agentTable, receiptWriter, *roomMaxTurns, *roomMaxCostUSD, *mcpMediationCanaryAgents)
	if harnessDeps != nil {
		harnessDeps.GoalLimits = goalLimits
		harnessDeps.TaskTools = *taskTools
		if sharedTasksEnabled(*sharedTasks, os.Getenv) {
			harnessDeps.EnableSharedTasks()
		}
		exploreOn := exploreEnabled(*explore, os.Getenv)
		if exploreOn {
			harnessDeps.EnableExplore()
		}
		if exploreWebEnabled(exploreOn, *exploreWeb, os.Getenv) {
			harnessDeps.EnableExploreWeb()
		} else if *exploreWeb || envTruthy(os.Getenv(exploreWebEnv)) {
			log.Printf("gateway: -explore-web açık ama -explore kapalı; internet araması açılmadı")
		}
		if workflowEnabled(*workflowFlag, os.Getenv) {
			harnessDeps.EnableWorkflow()
		}
		if lspEnabled(*lspFlag, os.Getenv) {
			if dir := lspDirSetting(*lspDirFlag, os.Getenv, lspHome()); dir != "" {
				harnessDeps.EnableLSP(dir)
				if line := lspManifestWarning(dir); line != "" {
					log.Print(line)
				}
				if lspAfterEditEnabled(*lspAfterEditFlag, os.Getenv) {
					harnessDeps.EnableLSPAfterEdit()
				}
			} else {
				log.Printf("gateway: -lsp açık ama LSP dizini bulunamadı (-lsp-dir); LSP aracı açılmadı")
			}
		} else if line := lspAfterEditIgnoredLine(lspAfterEditEnabled(*lspAfterEditFlag, os.Getenv), false); line != "" {
			log.Print(line)
		}
		if browserEnabled(*browserFlag, os.Getenv) {
			if dir := browserDirSetting(*browserDirFlag, os.Getenv, lspHome()); dir != "" {
				harnessDeps.EnableBrowser(dir)
				if line := browserManifestWarning(dir); line != "" {
					log.Print(line)
				}
			} else {
				log.Printf("gateway: -browser açık ama tarayıcı dizini bulunamadı (-browser-dir); Browser aracı açılmadı")
			}
		}
		if computerEnabled(*computerFlag, os.Getenv) {
			if dir := computerDirSetting(*computerDirFlag, os.Getenv, lspHome()); dir != "" {
				harnessDeps.EnableComputer(dir)
			} else {
				log.Printf("gateway: -computer açık ama dizini bulunamadı (-computer-dir); Computer araçları açılmadı")
			}
		}
		harnessDeps.Engine.WorkerWorktrees = workerWorktreesConfig(workerWorktreesEnabled(*workerWorktrees, os.Getenv), *worktreeBaseDir, workerWorktreeDirSetting(*workerWorktreeDir, os.Getenv), security.allowedWorkdirRoots)
		harnessDeps.Engine.WorkerWorktreeDir = workerWorktreesDir(*worktreeBaseDir, workerWorktreeDirSetting(*workerWorktreeDir, os.Getenv))
		applyCronTools(harnessDeps, *cronTools, *runnerKind, log.Printf)
		applyPluginRequest(harnessDeps, pluginRequestEnabled(*pluginRequest, os.Getenv), log.Printf)
		harnessDeps.Engine.MCPResources = mcpResourcesEnabled(*mcpResources, os.Getenv)
		harnessDeps.NotifyUserOff = !*notifyUser
		harnessDeps.SendFileOff = !*sendFile
		harnessDeps.ArtifactOff = !*artifact
		harnessDeps.ToolSearch = toolSearchMode
		harnessDeps.Engine.OllamaNumCtx = *ollamaNumCtx
		harnessDeps.Engine.FullToolTexts = !*shortTools
		harnessDeps.Engine.LaneYield = harnessDeps.YieldLane
		harnessDeps.Engine.SettleResult = harnessDeps.SettleOwedResult
		harnessDeps.Engine.ReceiptLink = harnessDeps.ReceiptLinkFor
		harnessDeps.Engine.AgentControl = harnessDeps
		// H7.1b: nothing an earlier run was carrying on goes on by itself; the
		// person resumes it.
		if n, err := httpapi.PauseGoalsOnStart(context.Background(), harnessDeps); err != nil {
			log.Printf("gateway: etkin hedefler duraklatılamadı: %v", err)
		} else if n > 0 {
			log.Printf("gateway: %d etkin hedef duraklatıldı (gateway yeniden başladı)", n)
		}
		// What Codex's own model list says about image input (H2.9a-2),
		// over the name table; asked only when a native turn meets an image.
		harnessDeps.Engine.ModelCatalog = modelCatalog
		harnessDeps.Engine.VaultReader = vaultread.New(vaultAgentReadDir, excludedPaths)
		harnessDeps.Engine.Notes = httpapi.NotesHost{Mem: mem}
		log.Printf("gateway: ajanlar vault'u %s dizininden okuyacak", vaultAgentReadDir)
		harnessDeps.Router = r
		harnessDeps.Engine.UserProfile = userProfileStore
		harnessDeps.Engine.Skills = skillTable
		if workspaceGraph != nil {
			harnessDeps.Engine.KnowledgeGraph = workspaceGraph
		}
	}
	// Amadeus#21: POST/GET/DELETE /v1/rooms replaces Amadeus#8's /v1/orchestrate
	// entirely. Rooms share the harness's own room.Store/RoomDispatcher rather
	// than owning a second copy - a room an HTTP caller creates and a room an
	// agent's own InviteAgent call creates are the same kind of row, seen
	// through the same store. No harness (-harness-dir empty) means no rooms
	// either: dispatch fundamentally needs H2's sessionlog/worker to exist.
	var rooms *httpapi.RoomsDeps
	if harnessDeps != nil && harnessDeps.Engine.Room != nil {
		rooms = &httpapi.RoomsDeps{
			Store: harnessDeps.Engine.Room, Dispatcher: harnessDeps.Engine.RoomDispatcher,
			Events:            harnessDeps.Events,
			Agents:            agentTable,
			Accounts:          pool,
			ResponderSelector: tools.NewOllamaResponderSelector(harnessDeps.Engine.Room, pool, agentTable),
			WorktreeBaseDir:   *worktreeBaseDir,
			MaxTurns:          *roomMaxTurns, MaxCostUSD: *roomMaxCostUSD,
		}
	}
	verificationPolicies, err := taskrunner.LoadVerificationPolicies(
		*tasksVerificationPolicy,
		serverTaskWorkDir(security.allowedWorkdirRoots),
	)
	if err != nil {
		log.Fatalf("gateway: task verification policy: %v", err)
	}
	var taskVerificationProfiles []taskrunner.VerificationPolicy
	if verificationPolicies != nil {
		taskVerificationProfiles = verificationPolicies.Policies
	}
	var chatSessions *httpapi.ChatStreamSessions
	if *harnessDir != "" {
		chatSessions, err = httpapi.NewChatStreamSessions(*harnessDir)
		if err != nil {
			log.Fatalf("gateway: chat stream state: %v", err)
		}
	}
	attachmentStore, err := httpapi.NewAttachmentStore(*attachmentsDir)
	if err != nil {
		log.Fatalf("gateway: attachment storage: %v", err)
	}
	chatTurns := turnregistry.New()
	cliUpdater := newCLIUpdater(cliAutoUpdateEnabled(*cliAutoUpdateFlag, os.Getenv), chatTurns, modelCatalog)
	chatJournal := openChatJournal(chatJournalEnabled(*chatJournalFlag, os.Getenv), *chatJournalPath, *harnessDir, log.Printf)
	chatAutoResume := openChatAutoResume(chatAutoResumeEnabled(*chatAutoResumeFlag, os.Getenv), *harnessDir, log.Printf)
	chatWakeup := openChatWakeup(chatWakeupEnabled(*chatWakeupFlag, os.Getenv), *harnessDir, log.Printf)
	wakeLocal, wakeZone := chatWakeupWhere(*runnerKind, os.Getenv("TZ"), os.Readlink)
	var storageMonitor *storageguard.Monitor
	if *harnessDir != "" {
		storageMonitor = storageguard.New(storageguard.DirProbe(*harnessDir), storageguard.DefaultInterval, log.Printf)
	}
	handler := httpapi.NewHandler(r, vaultCfgStore, security.bearerToken, mem, agentTable, rooms, skillsDeps, pool, accountAuth, harnessDeps,
		httpapi.WithGatewayVersion(gatewayVersion()),
		httpapi.WithAllowedOrigins(security.allowedOrigins),
		httpapi.WithProviderUsage(providerUsage),
		httpapi.WithSystemResources(systemresources.NewService(&systemresources.MacSource{}, cliExecutor.Processes, os.Getpid())),
		httpapi.WithUserProfileStore(userProfileStore),
		httpapi.WithModelCatalog(modelCatalog),
		httpapi.WithSecretsDir(*secretsDir),
		httpapi.WithSourceSummarySelector(summarySelector),
		httpapi.WithSourceEmbeddingService(sourceEmbeddings),
		httpapi.WithVaultSearch(vaultSearch),
		httpapi.WithChatStreamSessions(chatSessions), httpapi.WithTurnRegistry(chatTurns), httpapi.WithChatJournal(chatJournal),
		httpapi.WithChatAutoResume(chatAutoResume),
		httpapi.WithChatWakeup(chatWakeup, wakeLocal, wakeZone),
		httpapi.WithClaudeImport(claudeImportLister(claudeImportEnabled(*claudeImportFlag, os.Getenv),
			claudeImportDirSetting(*claudeImportDirFlag, os.Getenv, lspHome()), log.Printf)),
		httpapi.WithSubagentWake(subagentWakeEnabled(os.Getenv)),
		httpapi.WithMemoryReview(memoryReviewHarnessDir(memoryReviewEnabled(*memoryReviewFlag, os.Getenv), *harnessDir)),
		httpapi.WithGoalContinue(*goalContinue),
		httpapi.WithGoalBridgeContinue(*goalBridgeContinue),
		httpapi.WithAttachmentStore(attachmentStore),
		httpapi.WithAllowedWorkdirRoots(security.allowedWorkdirRoots),
		httpapi.WithTaskVerificationProfiles(taskVerificationProfiles),
		httpapi.WithTaskVerificationWorktreeCleanup(func(ctx context.Context, taskID int64) error {
			return taskrunner.CleanupVerificationWorktree(ctx, serverTaskWorkDir(security.allowedWorkdirRoots), *worktreeBaseDir, taskID)
		}),
		httpapi.WithCLIUpdater(cliUpdaterAPI(cliUpdater)),
		httpapi.WithBashSandboxSettings(bashSandboxSettings),
		httpapi.WithHooksFile(hooksFilePath(*harnessDir)),
		httpapi.WithStorageBlocked(storageMonitor.Blocked),
	)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if storageMonitor != nil {
		go storageMonitor.Run(ctx)
	}
	if harnessDeps != nil {
		stopBackgroundJobsOnShutdown(ctx, harnessDeps.Engine.Jobs, log.Printf)
		// H6.2b: settle the workers a stop cut short, then clean up merged worktrees
		// once an hour. Off the start's path; stops with the gateway.
		harnessDeps.StartWorkerWorktreeMaintenance(ctx, log.Printf)
	}
	sourceSummariesDone := make(chan struct{})
	sourceEmbeddingsDone := make(chan struct{})
	go func() {
		defer close(sourceEmbeddingsDone)
		sourceEmbeddings.Run(ctx)
	}()
	go func() {
		defer close(sourceSummariesDone)
		sourceSummaries.Run(ctx)
	}()
	go vaultSearch.Run(ctx)
	go chatTurns.RunCleanup(ctx)
	if cliUpdater != nil {
		go cliUpdater.Run(ctx)
	}
	go attachmentStore.RunCleanup(ctx.Done(), func(err error) {
		log.Printf("gateway: attachment cleanup failed: %v", err)
	})
	if harnessDeps != nil {
		hostname, _ := os.Hostname()
		// The start time keeps a later process that gets the same pid from
		// passing for this one (the worker closes its OWN half-run commands).
		ownerID := fmt.Sprintf("%s:%d:%x", hostname, os.Getpid(), time.Now().UnixNano())
		if closed, err := harnessDeps.RecoverOrphanTurns(ctx); err != nil {
			log.Printf("gateway: sahipsiz turlar kapatılamadı: %v", err)
		} else if closed > 0 {
			log.Printf("gateway: %d sahipsiz tur kapatıldı", closed)
		}
		go func() {
			if err := harnessDeps.RunWorker(ctx, ownerID); err != nil {
				log.Printf("gateway: harness worker durdu: %v", err)
			}
		}()
		log.Printf("gateway: harness worker etkin (owner=%s)", ownerID)
	}

	serverTaskRunner, err := buildServerTaskRunner(serverTaskRunnerConfig{
		SourceURL: *tasksSourceURL, Token: dashboardToken, Label: *runnerLabel, RunnerKind: *runnerKind,
		PollInterval: *tasksPollInterval, TaskMaxWallTime: *taskMaxWallTime, HarnessDir: *harnessDir, WorkdirRoots: security.allowedWorkdirRoots,
		Router: r, Harness: harnessDeps, VerificationPolicy: *tasksVerificationPolicy, WorktreeBaseDir: *worktreeBaseDir,
		GraphifyCommand: "",
		Graph:           workspaceGraph,
		Rooms:           rooms,
		// Amadeus#27 6d-2: EnvironmentID empty (no -center-url/-environment-id)
		// disables project cloning entirely - this runner cannot authenticate
		// a clone-credential request without a registered environment id.
		EnvironmentID:       *environmentID,
		AllowedProjectRoots: security.allowedProjectRoots,
	})
	if err != nil {
		log.Fatalf("gateway: %v", err)
	}
	// Amadeus#27 6a-1: register with the centre and heartbeat. Best-effort -
	// a centre that is down is logged, the gateway still serves.
	if *centerURL != "" {
		centerToken := os.Getenv(envfilter.EnvCenterToken)
		if centerToken == "" {
			centerToken = dashboardToken
		}
		reporter, err := environment.New(environment.Config{
			CenterURL: *centerURL, Token: centerToken, ID: *environmentID, Name: *environmentName,
			Kind: environment.Kind(*environmentKind), GatewayVersion: gatewayVersion(),
			AccountsConfigBaseDir: *accountsConfigBaseDir,
		}, pool, skillTable, log.Printf)
		if err != nil {
			log.Fatalf("gateway: %v", err)
		}
		go reporter.Run(ctx)

		// Amadeus#27 6a-2: the centre is the source of truth for rosters -
		// poll its fingerprint and pull the full agents/skills/accounts when it
		// moves. The per-collection -*-source bootstrap above still seeds the
		// first table; this keeps it current without a restart.
		syncer, err := centersync.New(*centerURL, centerToken,
			centersync.Tables{Agents: agentTable, Skills: skillTable, Accounts: pool},
			centersync.Paths{AgentsCache: *agentsCachePath, SkillsCache: *skillsCachePath, AccountsCache: *accountsCachePath, SkillsBaseDir: *skillsBaseDir},
			centersync.DefaultFetchers(), log.Printf)
		if err != nil {
			log.Fatalf("gateway: %v", err)
		}
		go syncer.Run(ctx)
	}

	var taskRunnerDone chan struct{}
	if serverTaskRunner != nil {
		taskRunnerDone = make(chan struct{})
		go func() {
			defer close(taskRunnerDone)
			serverTaskRunner.Run(ctx)
		}()
		log.Printf("taskrunner: server görevleri etkin (source=%s, label=%s)", *tasksSourceURL, *runnerLabel)
	}

	go syncer.Run(ctx, func(err error) { log.Printf("vaultsync: %v", err) })

	srv := &http.Server{
		Addr:              *addr,
		Handler:           handler,
		ReadHeaderTimeout: serverReadHeaderTimeout,
		IdleTimeout:       serverIdleTimeout,
		MaxHeaderBytes:    serverMaxHeaderBytes,
		// ReadTimeout and WriteTimeout deliberately stay zero: MCP request bodies
		// and SSE responses may remain active indefinitely while awaiting approval.
	}
	serve := srv.ListenAndServe
	transport := "HTTP"
	if *tlsCert != "" && *tlsKey != "" {
		serve = func() error { return srv.ListenAndServeTLS(*tlsCert, *tlsKey) }
		transport = "HTTPS"
	}

	log.Printf("gateway: listening on %s via %s (%d accounts loaded)", *addr, transport, pool.Len())
	// The resume clock and the goal loop (H7.1b) stop before the turns do:
	// nothing starts a turn while they shut down, and a goal turn the
	// shutdown stops is left to the next start's sweep.
	serverErr := runHTTPServer(ctx, srv, serve, log.Printf, func() {
		_ = chatAutoResume.Close()
		_ = chatWakeup.Close()
		httpapi.StopMemoryReview(harnessDeps)
		httpapi.StopGoalLoop(harnessDeps)
		httpapi.StopExplore(harnessDeps)
		httpapi.StopWorkflow(harnessDeps)
		httpapi.StopLSP(harnessDeps)
		httpapi.StopBrowser(harnessDeps)
		httpapi.StopComputer(harnessDeps)
	}, chatTurns.Shutdown)
	closeChatJournal(chatJournal, log.Printf) // after the turns have stopped writing
	if harnessDeps != nil {
		closeRequestLog(harnessDeps.Engine.RequestLog, log.Printf)
	}
	cancel()
	<-sourceSummariesDone
	<-sourceEmbeddingsDone
	waitForTaskRunner(taskRunnerDone, log.Printf)
	if harnessDeps != nil {
		closeBackgroundJobs(harnessDeps.Engine.Jobs, log.Printf)
	}
	if serverErr != nil {
		log.Fatalf("gateway: %v", serverErr)
	}
}

type serverTaskRunnerConfig struct {
	SourceURL, Token, Label, HarnessDir string
	RunnerKind                          string
	VerificationPolicy                  string
	WorktreeBaseDir                     string
	GraphifyCommand                     string
	Graph                               *knowledgegraph.Manager
	PollInterval                        time.Duration
	TaskMaxWallTime                     time.Duration
	WorkdirRoots                        []string
	Router                              *router.Router
	Harness                             *httpapi.HarnessDeps
	// Rooms lets this runner dispatch mode=loop tasks (Amadeus#27 6a-5a) into
	// the same room subsystem POST /v1/rooms uses. Nil (no harness, or rooms
	// never got built - see the "rooms" local in main()) leaves
	// taskrunner.Config.Rooms as a literal nil interface, not a
	// non-nil-interface-wrapping-nil-pointer - see buildServerTaskRunner.
	Rooms *httpapi.RoomsDeps
	// EnvironmentID/AllowedProjectRoots are Amadeus#27 6d-2 - see
	// taskrunner.Config's own doc comments on the fields of the same name.
	EnvironmentID       string
	AllowedProjectRoots []string
}

func buildServerTaskRunner(cfg serverTaskRunnerConfig) (*taskrunner.Runner, error) {
	if cfg.TaskMaxWallTime < 0 {
		return nil, errors.New("task-max-wall-time pozitif olmalı")
	}
	if err := validateTasksSourceURL(cfg.SourceURL); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.SourceURL) == "" {
		return nil, nil
	}
	if cfg.Harness == nil || cfg.Harness.Engine == nil || cfg.Harness.Broker == nil || cfg.Harness.Conversations == nil {
		return nil, errors.New("-tasks-source için çalışan bir -harness-dir gerekli")
	}
	runnerID, err := taskrunner.LoadOrCreateRunnerID(filepath.Join(cfg.HarnessDir, "task-runner-id"))
	if err != nil {
		return nil, err
	}
	var executor taskrunner.Executor = &taskrunner.GatewayExecutor{
		Router: cfg.Router, Engine: cfg.Harness.Engine, Broker: cfg.Harness.Broker,
		Conversations: cfg.Harness.Conversations, WorkDir: serverTaskWorkDir(cfg.WorkdirRoots),
	}
	workDir := serverTaskWorkDir(cfg.WorkdirRoots)
	graph := cfg.Graph
	if graph == nil && strings.TrimSpace(cfg.GraphifyCommand) != "" {
		var graphErr error
		graph, graphErr = knowledgegraph.New(cfg.GraphifyCommand)
		if graphErr != nil {
			return nil, graphErr
		}
	}
	if graph != nil {
		cfg.Harness.Engine.KnowledgeGraph = graph
		executor = &taskrunner.GraphExecutor{Base: executor, Graph: graph, WorkDir: workDir, Logf: log.Printf}
	}
	policies, err := taskrunner.LoadVerificationPolicies(cfg.VerificationPolicy, workDir)
	if err != nil {
		return nil, fmt.Errorf("task verification policy: %w", err)
	}
	if policies != nil {
		executor = &taskrunner.AgentVerifiedExecutor{Base: executor, WorkDir: workDir, WorktreeBaseDir: cfg.WorktreeBaseDir, Policies: *policies}
	}
	// Outermost, so the before/after snapshot spans everything below it,
	// verification included.
	executor = &taskrunner.ProgressGuardExecutor{Base: executor, WorkDir: workDir, Agents: cfg.Harness.Engine.Agents}
	// A nil cfg.Rooms must produce a literal nil taskrunner.RoomClient, not a
	// non-nil interface wrapping a nil *httpapi.RoomsDeps - the latter would
	// defeat Runner.unsupportedReason's `r.rooms == nil` check and let a
	// loop-mode task fall through to a dispatch attempt that only fails once
	// it reaches the room client (Amadeus#27 6a-5a).
	var rooms taskrunner.RoomClient
	if cfg.Rooms != nil {
		rooms = httpapi.NewTaskRunnerRoomClient(cfg.Rooms, cfg.WorkdirRoots, cfg.Harness)
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		homeDir = ""
	}
	return taskrunner.New(taskrunner.Config{
		SourceURL: cfg.SourceURL, Token: cfg.Token, RunnerID: runnerID, RunnerLabel: cfg.Label, RunnerKind: cfg.RunnerKind,
		PollInterval: cfg.PollInterval, TaskMaxWallTime: cfg.TaskMaxWallTime, Executor: executor, Logf: log.Printf,
		// A finished task whose report never reached the backend waits here
		// until it can be delivered - next poll, or next start of this
		// process. Without it the outcome would be lost, and a lost outcome
		// is what makes work look re-runnable (QA-1).
		OutcomeDir:      filepath.Join(cfg.HarnessDir, "task-outcomes"),
		WorktreeBaseDir: cfg.WorktreeBaseDir, AllowedWorkdirRoots: cfg.WorkdirRoots,
		Rooms: rooms, HomeDir: homeDir,
		EnvironmentID: cfg.EnvironmentID, AllowedProjectRoots: cfg.AllowedProjectRoots,
		NotifyUserOff: cfg.Harness.NotifyUserOff,
	})
}

func validateTasksSourceURL(source string) error {
	source = strings.TrimSpace(source)
	if source == "" {
		return nil
	}
	if strings.HasPrefix(source, "-") {
		return fmt.Errorf("-tasks-source must be an absolute HTTP(S) URL, got flag-like value %q", source)
	}
	parsed, err := url.Parse(source)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return fmt.Errorf("-tasks-source must be an absolute HTTP(S) URL: %q", source)
	}
	return nil
}

func serverTaskWorkDir(roots []string) string {
	if len(roots) > 0 {
		return roots[0]
	}
	workDir, err := os.Getwd()
	if err != nil {
		return "."
	}
	return workDir
}

// gatewayVersion is what the centre records for this environment: the
// module's VCS revision when built from a checkout (go's own -buildvcs
// stamp), else "dev".
func gatewayVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 7 {
				return s.Value[:7]
			}
		}
	}
	return "dev"
}

func defaultRunnerLabel() string {
	hostname, err := os.Hostname()
	if err != nil || strings.TrimSpace(hostname) == "" {
		return "sunucu"
	}
	return hostname
}

func waitForTaskRunner(done <-chan struct{}, logf func(string, ...any)) {
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(taskRunnerStopTimeout):
		logf("taskrunner: düzgün kapanma zaman aşımına uğradı")
	}
}

type securityConfig struct {
	bearerToken         string
	allowedWorkdirRoots []string
	// allowedProjectRoots is Amadeus#27 6d-1 - unlike allowedWorkdirRoots,
	// NOT required even in secure mode (see the missing-config check
	// below): nothing consumes it yet, only 6d-2's clone logic will. Making
	// it mandatory now would demand a flag update on every already-secured
	// deployment for a feature that does not exist yet.
	allowedProjectRoots []string
	allowedOrigins      []string
}

func validateSecurityConfig(
	bearerToken, workdirRootsCSV, projectRootsCSV, originsCSV, addr, tlsCert, tlsKey string,
	behindTLSProxy, allowInsecure bool,
) (securityConfig, error) {
	config := securityConfig{
		bearerToken:         bearerToken,
		allowedWorkdirRoots: splitCSV(workdirRootsCSV),
		allowedProjectRoots: splitCSV(projectRootsCSV),
		allowedOrigins:      splitCSV(originsCSV),
	}

	if !allowInsecure {
		if (tlsCert == "") != (tlsKey == "") {
			return securityConfig{}, errors.New("-tls-cert and -tls-key must be provided together")
		}
		loopback := isLoopbackAddress(addr)
		if behindTLSProxy && !loopback {
			return securityConfig{}, errors.New("-behind-tls-proxy requires -addr to use a loopback host (127.0.0.1, ::1, or localhost)")
		}
		if !loopback && tlsCert == "" {
			return securityConfig{}, errors.New("non-loopback -addr requires -tls-cert/-tls-key; otherwise bind to loopback behind a TLS proxy or use -allow-insecure for development")
		}

		var missing []string
		if config.bearerToken == "" {
			missing = append(missing, "AMADEUS_GATEWAY_TOKEN")
		}
		if len(config.allowedWorkdirRoots) == 0 {
			missing = append(missing, "-allowed-workdir-roots")
		}
		if len(config.allowedOrigins) == 0 {
			missing = append(missing, "-allowed-origins")
		}
		if len(missing) > 0 {
			return securityConfig{}, fmt.Errorf("missing secure configuration %s; set every value or use -allow-insecure for loopback-only development", strings.Join(missing, ", "))
		}
	}

	for _, root := range config.allowedWorkdirRoots {
		if root == winpath.EveryDrive && runtime.GOOS == "windows" {
			continue
		}
		if !filepath.IsAbs(root) {
			return securityConfig{}, fmt.Errorf("-allowed-workdir-roots entries must be absolute: %q", root)
		}
	}
	for _, root := range config.allowedProjectRoots {
		if !filepath.IsAbs(root) {
			return securityConfig{}, fmt.Errorf("-allowed-project-roots entries must be absolute: %q", root)
		}
	}
	for i, origin := range config.allowedOrigins {
		if origin == noBrowserOrigins {
			if len(config.allowedOrigins) != 1 {
				return securityConfig{}, errors.New("-allowed-origins 'none' cannot be combined with browser origins")
			}
			continue
		}
		// CORS is not the authentication boundary; the bearer token is. The
		// literal null origin lets the packaged file:// renderer read responses,
		// despite also covering other opaque origins such as sandboxed iframes.
		if origin == "null" {
			continue
		}
		parsed, err := url.Parse(origin)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil ||
			(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
			return securityConfig{}, fmt.Errorf("-allowed-origins entries must be origins (scheme and host, with optional port): %q", origin)
		}
		config.allowedOrigins[i] = parsed.Scheme + "://" + parsed.Host
	}

	return config, nil
}

func isLoopbackAddress(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func runHTTPServer(ctx context.Context, srv *http.Server, serve func() error, logf func(string, ...any), shutdown ...func()) error {
	stopTurns := sync.OnceFunc(func() {
		for _, stop := range shutdown {
			stop()
		}
	})
	defer stopTurns()

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- serve()
	}()

	select {
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		logf("gateway: shutdown signal received; background jobs cancelled")
	}

	stopTurns()
	logf("gateway: draining HTTP connections (timeout=%s)", serverShutdownTimeout)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), serverShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logf("gateway: graceful HTTP shutdown did not complete: %v", err)
	}

	logf("gateway: closing remaining HTTP connections")
	if err := srv.Close(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("close HTTP server: %w", err)
	}

	if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	logf("gateway: shutdown complete")
	return nil
}

// closeRequestLog closes the request log once no turn can write to it.
func closeRequestLog(rec harness.RequestRecorder, logf func(string, ...any)) {
	c, ok := rec.(io.Closer)
	if !ok {
		return
	}
	if err := c.Close(); err != nil {
		logf("gateway: istek günlüğü kapatılamadı: %v", err)
	}
}

// stopBackgroundJobsOnShutdown starts killing every Bash background job
// (H2.4) the moment ctx is done - the shutdown signal - on its own goroutine,
// instead of after the HTTP server's drain (up to 30 s), the source workers
// and the task runner. The desktop app SIGKILLs the gateway two seconds
// after SIGTERM, and jobs run in their own process groups: whatever is still
// running then is orphaned. Close refuses new jobs from its first moment and
// waits tools.JobShutdownGrace (1 s) between SIGTERM and SIGKILL, inside that
// window. The returned channel is closed when every job has been stopped.
//
// Not covered, a known limit: a gateway that dies by SIGKILL, a panic or
// log.Fatalf never gets here, and its jobs are orphaned.
func stopBackgroundJobsOnShutdown(ctx context.Context, jobs *tools.JobManager, logf func(string, ...any)) <-chan struct{} {
	done := make(chan struct{})
	if jobs == nil {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		<-ctx.Done()
		closeBackgroundJobs(jobs, logf)
	}()
	return done
}

// closeBackgroundJobs kills every Bash background job still running (H2.4).
// Called once more at the very end of main: Close is idempotent and returns
// when the close stopBackgroundJobsOnShutdown began has finished, so main
// does not exit while jobs are still being stopped. A turn still finishing
// cannot start a job after the close (the manager refuses, and kills one
// caught between reserve and adopt itself).
func closeBackgroundJobs(jobs *tools.JobManager, logf func(string, ...any)) {
	if jobs == nil {
		return
	}
	if n := jobs.Running(); n > 0 {
		logf("gateway: %d arka plan işi durduruluyor", n)
	}
	jobs.Close()
}

func splitCSV(value string) []string {
	var result []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			result = append(result, item)
		}
	}
	return result
}

// hooksFilePath is the user's hook file, empty when the harness is off.
func hooksFilePath(harnessDir string) string {
	if harnessDir == "" {
		return ""
	}
	return filepath.Join(harnessDir, harnesshooks.FileName)
}

// buildHarnessDeps wires the native engine's own state (Amadeus#20).
//
// Most collaborators here are optional in the same additive way harness.Loop's
// options are. Pending and conversations are exceptions: without them a paused
// or completed session cannot continue faithfully, so the endpoints stay
// disabled rather than quietly offering a weaker promise.
func buildHarnessDeps(harnessDir, secretsDir, configBaseDir, dashboardBaseURL, dashboardToken string, projectClient *agents.ProjectInstructionsClient, pool *accounts.Table, agentTable *agents.Table, receipts *receipt.Writer, roomMaxTurns int, roomMaxCostUSD float64, mcpMediationCanaryAgents string) *httpapi.HarnessDeps {
	if harnessDir == "" {
		log.Printf("gateway: -harness-dir boş - /v1/harness uçları DEVRE DIŞI")
		return nil
	}

	pendingStore, err := pending.NewStore(filepath.Join(harnessDir, "pending"))
	if err != nil {
		log.Printf("gateway: duraklatılan oturum deposu açılamadı, /v1/harness uçları DEVRE DIŞI: %v", err)
		return nil
	}
	conversationStore, err := conversation.NewStore(filepath.Join(harnessDir, "conversations"))
	if err != nil {
		log.Printf("gateway: oturum konuşması deposu açılamadı, /v1/harness uçları DEVRE DIŞI: %v", err)
		return nil
	}
	eventStore, err := sessionlog.Open(filepath.Join(harnessDir, "events.db"))
	if err != nil {
		log.Printf("gateway: oturum olay günlüğü açılamadı, /v1/harness uçları DEVRE DIŞI: %v", err)
		return nil
	}

	broker := harnessapproval.NewBroker()
	deps := &engine.Deps{
		Accounts:           pool,
		Agents:             agentTable,
		RoomEvents:         eventStore,
		Receipts:           receipts,
		Pending:            pendingStore,
		Asker:              broker,
		SecretsDir:         secretsDir,
		ConfigBaseDir:      configBaseDir,
		AuditPath:          filepath.Join(harnessDir, "approvals.jsonl"),
		MediationAuditPath: filepath.Join(harnessDir, "mcp-mediation-audit.jsonl"),
		RoomMaxTurns:       roomMaxTurns,
		RoomMaxCostUSD:     roomMaxCostUSD,
		// No tool writes into the state directory (H5.1e).
		HarnessStateRoot: harnessDir,
		// Its own file, not user-profile.json (H3.2a, taskmodels).
		TaskModels: taskmodels.NewStore(filepath.Join(harnessDir, taskmodels.FileName)),
	}
	if projectClient != nil && projectClient.Configured() {
		deps.ProjectSources = projectClient
	}
	if strings.TrimSpace(dashboardBaseURL) != "" {
		deps.Recaller = engine.NewDashboardChatRecaller(dashboardBaseURL, dashboardToken)
		deps.AppControl = engine.NewDashboardAppControl(dashboardBaseURL, dashboardToken)
	}
	if canaryIDs := splitCSV(mcpMediationCanaryAgents); len(canaryIDs) > 0 {
		deps.MediationCanaryAgentIDs = make(map[string]bool, len(canaryIDs))
		for _, id := range canaryIDs {
			deps.MediationCanaryAgentIDs[id] = true
		}
		log.Printf("gateway: OA-02 dış MCP mediation canary ajanları: %v", canaryIDs)
	}

	if store, err := history.Open(filepath.Join(harnessDir, "history.db")); err != nil {
		log.Printf("gateway: konuşma geçmişi açılamadı, Recall aracı devre dışı: %v", err)
	} else {
		deps.History = store
	}

	// Like history: a request log that will not open costs the log, never
	// the gateway. Closed by closeRequestLog at shutdown.
	if store, err := requestlog.Open(filepath.Join(harnessDir, "requests.db")); err != nil {
		log.Printf("gateway: istek günlüğü açılamadı, model istekleri kaydedilmeyecek: %v", err)
	} else {
		deps.RequestLog = store
	}

	// Full Bash output that does not fit the model's budget (H2.3a). Opening
	// sweeps files older than tools.SpillRetention. A spill root that will not
	// open costs the file, never the gateway: Bash still truncates head + tail.
	if root, err := tools.OpenSpillRoot(filepath.Join(harnessDir, "spill")); err != nil {
		log.Printf("gateway: spill dizini açılamadı, uzun komut çıktısı dosyaya yazılmayacak: %v", err)
	} else {
		deps.Spill = root
	}

	// Bash background jobs (H2.4): one manager for every session of this
	// process. Closed in main as soon as shutdown begins
	// (stopBackgroundJobsOnShutdown) - every running job is killed then, none
	// outlives a gateway that shuts down normally.
	deps.Jobs = tools.NewJobManager()

	// Read-before-edit (H2.5a): one record of what each session has read, in
	// memory only. The bridge rebuilds its registry every turn, so the record
	// has to live here to survive from one turn to the next.
	deps.Files = tools.NewFileStateManager()
	// Context measurements (H2.7a): each native session's last real context
	// size, carried from one turn's Loop to the next for compaction.
	deps.ContextUsage = harness.NewContextLedger()

	// Checkpoints (H2.5b): what Write and Edit overwrite, per session and
	// turn, so a turn can be undone (/v1/harness/sessions/{id}/checkpoints).
	// Opening sweeps records older than checkpoint.Retention. A store that
	// will not open costs undo, never the gateway: the tools write as before.
	if store, err := checkpoint.Open(filepath.Join(harnessDir, "checkpoints")); err != nil {
		log.Printf("gateway: checkpoint dizini açılamadı, dosya değişiklikleri geri alınamayacak: %v", err)
	} else {
		deps.Checkpoints = store
	}

	// Images native tool results show the model (H2.9a-2). Opening sweeps
	// blobs unused for mediastore.Retention and bounds the root at
	// mediastore.MaxTotalBytes, keeping every image a paused turn (pending)
	// will send again on resume. A store that will not open costs the
	// images, never the gateway: the model gets the text summary with a note.
	if store, err := mediastore.OpenWithOptions(filepath.Join(harnessDir, "media"),
		mediastore.Options{Protected: harness.PendingMediaDigests(pendingStore)}); err != nil {
		log.Printf("gateway: görsel deposu açılamadı, araçların okuduğu görseller modele verilmeyecek: %v", err)
	} else {
		deps.Media = store
	}

	if store, err := harnessmemory.Open(filepath.Join(harnessDir, "memory")); err != nil {
		log.Printf("gateway: kalıcı bellek açılamadı, Memory aracı devre dışı: %v", err)
	} else {
		deps.Memory = store
	}

	if store, err := room.Open(filepath.Join(harnessDir, "rooms.db")); err != nil {
		log.Printf("gateway: oda deposu açılamadı, oda tool'ları devre dışı: %v", err)
	} else {
		deps.Room = store
		// The dispatcher enqueues onto eventStore, the exact same inbox
		// RunWorker below already polls - a mentioned agent's turn is a
		// perfectly ordinary queued turn from the worker's point of view.
		deps.RoomDispatcher = httpapi.NewRoomDispatcherWithRooms(eventStore, store, pool)
	}

	if list, err := harnessapproval.LoadAllowlist(filepath.Join(harnessDir, "allowlist.json")); err != nil {
		// A corrupt allowlist is deliberately an error rather than a silent
		// reset (Adım 3): resetting would drop permissions the user granted
		// without ever telling them. "always" degrades to "session" until the
		// file is fixed.
		log.Printf("gateway: izin listesi okunamadı, 'always' kararları kalıcı OLMAYACAK: %v", err)
	} else {
		deps.Allowlist = list
	}
	// Permission rules (H5.1c) live next to the allowlist. A broken file never
	// stops the gateway: what cannot be used is logged (rule id and reason,
	// not the path) and left out, and the file is re-read when it changes.
	deps.Rules = harnessapproval.NewRuleSet(filepath.Join(harnessDir, harnessapproval.RulesFileName), func(format string, args ...any) {
		log.Printf("gateway: "+format, args...)
	})
	// The user's hooks (H8.1a) live beside the rules; without the file they do
	// nothing.
	deps.Hooks = harnesshooks.New(hooksFilePath(harnessDir), func(format string, args ...any) {
		log.Printf("gateway: "+format, args...)
	})

	// Reporting the count at startup makes a restart with unfinished work
	// visible in the log instead of only in the dashboard.
	if sessions, err := pendingStore.List(); err != nil {
		log.Printf("gateway: bekleyen onaylar taranırken: %v", err)
	} else if len(sessions) > 0 {
		log.Printf("gateway: %d oturum onay bekliyor (GET /v1/harness/sessions?state=pending)", len(sessions))
	}

	harnessDeps := httpapi.NewHarnessDeps(deps, broker, pendingStore, conversationStore)
	harnessDeps.Events = eventStore
	return harnessDeps
}

// cronToolsDefault is -cron-tools' default: on, since the live try of
// 2026-12-12 (rules made, run and delivered against a real backend).
const cronToolsDefault = true

// applyCronTools gives the harness the cron tools' backend (H7.2a, H7.2b): the
// dashboard client the app-control tools already use, only with the switch on
// and only where that client was built (it needs the dashboard's address). It
// also tells them where a rule made in a chat will run (runnerKind, this
// gateway's -tasks-runner-kind) and, on a desktop gateway only, the zone the
// Mac is in: a server gateway's own zone says nothing of the user's, so there
// CronCreate asks for one.
func applyCronTools(deps *httpapi.HarnessDeps, enabled bool, runnerKind string, logf func(string, ...any)) {
	if !enabled || deps == nil || deps.Engine == nil {
		return
	}
	backend, ok := deps.Engine.AppControl.(tools.AutomationBackend)
	if !ok {
		// The switch is on and nothing changes: say why once, or it looks like
		// the tools are simply missing (H3).
		if logf != nil {
			logf("gateway: -cron-tools açık ama zamanlanmış iş araçları kayda girmedi: dashboard adresi yok (-agents-source ya da -accounts-source ver)")
		}
		return
	}
	deps.Automations = backend
	deps.AutomationRunner = taskrunner.RunnerDesktop
	if runnerKind == taskrunner.RunnerServer {
		deps.AutomationRunner = taskrunner.RunnerServer
		return
	}
	deps.AutomationTimezone = gatewayZoneName(os.Getenv("TZ"), os.Readlink)
}

// mcpResourcesDefault is -mcp-resources's default: off, reading connectors'
// resources is opt-in.
const mcpResourcesDefault = false

// mcpResourcesEnv is the environment switch of -mcp-resources.
const mcpResourcesEnv = "AMADEUS_MCP_RESOURCES"

// mcpResourcesEnabled is the single switch for ListMcpResourcesTool and
// ReadMcpResourceTool (H8.3): the -mcp-resources flag or AMADEUS_MCP_RESOURCES.
func mcpResourcesEnabled(flagValue bool, getenv func(string) string) bool {
	return flagValue || envTruthy(getenv(mcpResourcesEnv))
}

// pluginRequestDefault is -plugin-request's default: off, a tool that asks the
// person to install something is opt-in.
const pluginRequestDefault = false

// pluginRequestEnv is the environment switch of -plugin-request.
const pluginRequestEnv = "AMADEUS_PLUGIN_REQUEST"

// pluginRequestEnabled is the single switch for RequestPluginInstall (H8.2-4):
// the -plugin-request flag or AMADEUS_PLUGIN_REQUEST. Off by default.
func pluginRequestEnabled(flagValue bool, getenv func(string) string) bool {
	return flagValue || envTruthy(getenv(pluginRequestEnv))
}

// applyPluginRequest gives the harness the plugin store's reader for
// RequestPluginInstall: the dashboard client the app-control tools already
// use, only with the switch on and only where that client was built (it needs
// the dashboard's address).
func applyPluginRequest(deps *httpapi.HarnessDeps, enabled bool, logf func(string, ...any)) {
	if !enabled || deps == nil || deps.Engine == nil {
		return
	}
	backend, ok := deps.Engine.AppControl.(tools.PluginBackend)
	if !ok {
		if logf != nil {
			logf("gateway: -plugin-request açık ama eklenti isteği aracı kayda girmedi: dashboard adresi yok (-agents-source ya da -accounts-source ver)")
		}
		return
	}
	deps.PluginRequests = backend
}

// legacyBridgeRouteAllowed answers bridgeauth's hook: the older Codex route
// (bridge token in Codex's environment) is acceptable only while the cage is
// off, when a command can read everything anyway. Read afresh on each call,
// since the setting can change while the gateway runs.
func legacyBridgeRouteAllowed() bool {
	mode := sandbox.Snapshot().Config.Mode
	// Windows has no cage, so auto runs commands like off does, and the helper
	// route's paths cannot be written there (see bridgeauth.helperCommand).
	return mode == sandbox.Off || runtime.GOOS == "windows" && mode != sandbox.Strict
}
