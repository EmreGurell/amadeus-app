package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"amadeus/internal/envfilter"
	"amadeus/internal/harness/sandbox"
	"amadeus/internal/httpapi"
)

const bashSandboxProtectEnv = "AMADEUS_BASH_SANDBOX_PROTECT"

// pathClass says what the Bash cage does with a path the gateway is told about.
type pathClass int

const (
	// protectWrite: the gateway reads it at run time; commands may read it but
	// not change it, even when it sits under a folder they may write in.
	protectWrite pathClass = iota + 1
	// protectAll: credentials; commands may neither read nor write it.
	protectAll
	// writeRoots: names the folders commands may write in.
	writeRoots
	// openByDesign: a place commands are meant to work in.
	openByDesign
	// elsewhere: closed by another mechanism (the harness state roots).
	elsewhere
)

type pathUse struct {
	class pathClass
	why   string
}

// pathFlags are the gateway flags whose value is a file or directory, with what
// the cage does with each. Every flag is in this table or in notPathFlags (a
// test fails on one that is in neither), because a path the gateway reads at
// run time and a command may rewrite is a way out of the cage: the next start
// runs what the command wrote, or trusts what it changed (H5.2b review 1).
var pathFlags = map[string]pathUse{
	"accounts":                  {protectWrite, "account roster (file)"},
	"accounts-cache":            {protectWrite, "account roster cache"},
	"roles":                     {protectWrite, "role routing file"},
	"agents":                    {protectWrite, "agent roster (file)"},
	"agents-cache":              {protectWrite, "agent roster cache"},
	"skills-cache":              {protectWrite, "skill roster cache"},
	"skills-dir":                {protectWrite, "skill content the gateway materializes and runs MCP configs from"},
	"receipt-dir":               {protectWrite, "audit receipts: a command must not rewrite its own audit trail"},
	"attachments-dir":           {protectWrite, "uploaded and sent files the gateway serves"},
	"vault-config":              {protectWrite, "vault repository settings"},
	"vault-clone":               {protectWrite, "the gateway's own vault checkout; vault writes go through the approval queue"},
	"vault-index":               {protectWrite, "semantic search index"},
	"vault-read-dir":            {protectWrite, "the vault agents read; writing it from Bash would skip the approval queue"},
	"approval-log":              {protectWrite, "memory approval queue log"},
	"user-profile":              {protectWrite, "user profile file"},
	"tasks-verification-policy": {protectWrite, "administrator-owned policy outside the task workspace"},
	"graphify-command":          {protectWrite, "an executable the gateway runs outside the cage"},
	"tls-cert":                  {protectWrite, "TLS certificate"},
	"accounts-config-base-dir":  {protectAll, "each account's CLI config directory: login credentials"},
	"secrets-dir":               {protectAll, "API keys and OAuth tokens"},
	"tls-key":                   {protectAll, "TLS private key"},
	"chat-journal-path":         {protectAll, "chat journal database: every chat"},
	"harness-dir":               {elsewhere, "the harness state roots are closed by the session policy; the agents' workspaces inside stay writable"},
	"worktree-base-dir":         {openByDesign, "task worktrees: where commands work"},
	"worker-worktree-dir":       {openByDesign, "worker worktrees: where the invited agent's commands work"},
	"allowed-workdir-roots":     {writeRoots, "these are the folders commands may write in"},
	"allowed-project-roots":     {writeRoots, "project folders, same"},
	"lsp-dir":                   {protectWrite, "the language servers' programs, run outside the Bash cage (in their own); a command must not replace them"},
	"browser-dir":               {protectWrite, "the Browser tool's Chromium, run in its own cage; a command must not replace it"},
	"computer-dir":              {protectAll, "which apps and bots the person allowed, and the driver's socket: whoever reaches it uses the apps"},
	"claude-import-dir":         {protectWrite, "the terminal's Claude Code chats the gateway reads to offer them for import; a command must not plant one"},
	"bash-sandbox-protect":      {protectWrite, "the cage's own list (repeatable; AMADEUS_BASH_SANDBOX_PROTECT, colon separated)"},
}

// notPathFlags are the flags that name no file or directory.
var notPathFlags = map[string]bool{
	"addr": true, "accounts-source": true, "agents-source": true, "skills-source": true,
	"vault-excluded-paths":    true, // path prefixes inside the vault API, not file system paths
	"vault-sync-interval-min": true, "chat-journal": true, "cli-auto-update": true, "chat-auto-resume": true,
	"chat-wakeup": true, "memory-review": true, "room-max-turns": true, "room-max-cost-usd": true, "goal-max-turns": true,
	"goal-max-turns-ceiling": true, "goal-continue": true, "goal-bridge-continue": true, "task-tools": true, "worker-worktrees": true, "shared-tasks": true, "explore": true, "explore-web": true, "workflow": true, "lsp": true, "browser": true, "computer": true, "lsp-after-edit": true, "claude-import": true,
	"cron-tools": true, "plugin-request": true, "mcp-resources": true, "notify-user": true, "send-file": true, "artifact": true, "tool-search": true, "short-tools": true,
	"ollama-num-ctx": true, "goal-token-budget-ceiling": true, "mcp-mediation-canary-agents": true,
	"tasks-source": true, "tasks-runner-kind": true, "runner-label": true, "task-max-wall-time": true,
	"tasks-poll-interval": true, "allow-insecure": true, "allowed-origins": true, "behind-tls-proxy": true,
	"center-url": true, "environment-id": true, "environment-name": true, "environment-kind": true,
	"bash-env": true, "bash-env-allow": true, "bash-sandbox": true, "bash-sandbox-keychain": true,
}

// pathEnv are the AMADEUS_ variables that hold a path and may be in the
// gateway's environment (launchers, unit files); each is closed like a flag.
var pathEnv = map[string]pathUse{
	"AMADEUS_HOME":                 {protectAll, "state directory of the terminal client (default ~/.amadeus)"},
	"AMADEUS_SECRETS_DIR":          {protectAll, "secrets directory"},
	"AMADEUS_APNS_KEY_PATH":        {protectAll, "push notification signing key"},
	"AMADEUS_LOCAL_OWNER_KEY_PATH": {protectAll, "local owner key"},
	"AMADEUS_ENV_FILE":             {protectAll, "environment file with credentials"},
	"AMADEUS_DASHBOARD_DB_PATH":    {protectAll, "backend database: tasks, chats, accounts"},
	"AMADEUS_BACKUP_DIR":           {protectWrite, "backups"},
	"AMADEUS_LSP_DIR":              {protectWrite, "the language servers' programs, same as -lsp-dir"},
	"AMADEUS_BROWSER_DIR":          {protectWrite, "the Browser tool's Chromium, same as -browser-dir"},
	"AMADEUS_COMPUTER_DIR":         {protectAll, "the Computer tools' permissions and socket, same as -computer-dir"},
	"AMADEUS_CLAUDE_IMPORT_DIR":    {protectWrite, "the terminal's Claude Code chats, same as -claude-import-dir"},
	"AMADEUS_WORKER_WORKTREE_DIR":  {openByDesign, "worker worktrees: where the invited agent's commands work"},
}

// stringList is a repeatable flag: each use names ONE path, taken whole, so a
// path with a colon in it can be given this way. (The environment variable is
// the colon-separated form; see splitProtectEnv.)
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }

func (l *stringList) Set(v string) error {
	if v = strings.TrimSpace(v); v != "" {
		*l = append(*l, v)
	}
	return nil
}

// splitProtectEnv reads AMADEUS_BASH_SANDBOX_PROTECT: paths separated by colons.
// A path that contains a colon cannot be written this way; give it with the flag.
func splitProtectEnv(v string) []string {
	var out []string
	for _, p := range strings.Split(v, string(os.PathListSeparator)) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// gatewayProtection collects what the cage must keep commands away from: every
// path flag and path-valued variable by its class, the -bash-sandbox-protect
// list (flag and environment), and the directory the gateway executable is in
// (a command that replaced it would run outside the cage at the next start).
// Relative paths are the gateway's own: they resolve against cwd.
func gatewayProtection(fs *flag.FlagSet, protect []string, getenv func(string) string, exe, cwd string) sandbox.Protection {
	var write, all []string
	// One value is one path (a colon is part of it, as on the flag).
	add := func(class pathClass, v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		if !filepath.IsAbs(v) {
			v = filepath.Join(cwd, v)
		}
		v = filepath.Clean(v)
		switch class {
		case protectWrite:
			write = append(write, v)
		case protectAll:
			all = append(all, v)
		}
	}
	fs.VisitAll(func(f *flag.Flag) {
		use, ok := pathFlags[f.Name]
		if !ok || f.Name == "bash-sandbox-protect" {
			return
		}
		add(use.class, f.Value.String())
		if f.Name == "harness-dir" && strings.TrimSpace(f.Value.String()) != "" {
			// The cage's own setting (H5.2e): a command must not read it or
			// switch its own cage off by rewriting it, wherever the harness
			// directory is, under a folder the command may write in or not.
			add(protectAll, filepath.Join(strings.TrimSpace(f.Value.String()), sandbox.SettingFileName))
			add(protectAll, filepath.Join(strings.TrimSpace(f.Value.String()), sandbox.NetworkSettingFileName))
			// The memory review's switch, counters and change log (H4.2a): a
			// command must not read what the memory was changed from and to,
			// nor turn the review on or rewrite its log by writing there.
			add(protectAll, filepath.Join(strings.TrimSpace(f.Value.String()), httpapi.MemoryReviewDirName))
			add(protectAll, httpapi.NotesHistoryDir(f.Value.String()))
		}
	})
	for name, use := range pathEnv {
		add(use.class, getenv(name))
	}
	for _, p := range protect {
		add(protectWrite, p)
	}
	for _, p := range splitProtectEnv(getenv(bashSandboxProtectEnv)) {
		add(protectWrite, p)
	}
	if exe != "" {
		dir := filepath.Dir(exe)
		add(protectWrite, dir)
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			add(protectWrite, filepath.Dir(real))
		}
	}
	return sandbox.Protection{Write: uniqueSorted(write), All: uniqueSorted(all)}
}

func uniqueSorted(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// checkBashSandboxEnv refuses the one combination that defeats the cage: with
// the sandbox wanted, a command that inherits the gateway's whole environment
// holds its bearer token and talks to the API over the open network.
func checkBashSandboxEnv(cfg sandbox.Config, mode envfilter.Mode) error {
	if cfg.Mode == sandbox.Off || cfg.Mode == "" || mode != envfilter.Inherit {
		return nil
	}
	return fmt.Errorf("-bash-sandbox=%s ile -bash-env=inherit birlikte kullanılamaz: kafes açıkken gateway'in sırları komuta geçemez (-bash-env=scrub ya da allowlist kullan) / "+
		"-bash-sandbox=%s cannot be used together with -bash-env=inherit: with the cage on, the gateway's secrets must not reach a command (use -bash-env=scrub or allowlist)", cfg.Mode, cfg.Mode)
}
