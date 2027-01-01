package envfilter

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// nonSecretNames are the AMADEUS_ names the code and the deploy files mention
// that carry no credential, each with the reason. Every other name must be one
// the filter drops: a new variable fails the tests below until someone
// classifies it.
var nonSecretNames = map[string]string{
	"AMADEUS_SESSION_ID":             "caller identity marker the Bash tool adds on purpose",
	"AMADEUS_APP_BUNDLE_ID":          "the bundle id of the desktop app",
	"AMADEUS_HOME":                   "directory",
	"AMADEUS_GATEWAY_URL":            "address",
	"AMADEUS_API_URL":                "address",
	"AMADEUS_TASKS_VPS_URL":          "address",
	"AMADEUS_CENTER_URL":             "address",
	"AMADEUS_PUBLIC_URL":             "address",
	"AMADEUS_PUBLIC_HOSTS":           "host names",
	"AMADEUS_SITE_ADDRESS":           "host name",
	"AMADEUS_BACKEND_CPUS":           "container limit",
	"AMADEUS_BACKEND_MEMORY":         "container limit",
	"AMADEUS_GATEWAY_CPUS":           "container limit",
	"AMADEUS_GATEWAY_MEMORY":         "container limit",
	"AMADEUS_GO_BUILD_FLAGS":         "build option",
	"AMADEUS_AGENT_CLIS":             "npm package names",
	"AMADEUS_PUSH_APPROVALS":         "feature switch",
	"AMADEUS_PUSH_NOTICES":           "feature switch",
	"AMADEUS_GATEWAY_PROXY":          "address of the gateway upstream in compose",
	"AMADEUS_CHAT_JOURNAL":           "feature switch",
	"AMADEUS_CHAT_WAKEUP":            "feature switch",
	"AMADEUS_PLUGIN_REQUEST":         "feature switch",
	"AMADEUS_MCP_RESOURCES":          "feature switch",
	"AMADEUS_SHARED_TASKS":           "feature switch",
	"AMADEUS_EXPLORE":                "feature switch",
	"AMADEUS_EXPLORE_WEB":            "feature switch",
	"AMADEUS_WORKFLOW":               "feature switch",
	"AMADEUS_BROWSER":                "feature switch",
	"AMADEUS_COMPUTER":               "feature switch",
	"AMADEUS_COMPUTER_DIR":           "directory",
	"AMADEUS_BROWSER_DIR":            "directory",
	"AMADEUS_PHONE_HOST":             "host name the phone uses, no credential",
	"AMADEUS_LSP":                    "feature switch",
	"AMADEUS_LSP_AFTER_EDIT":         "feature switch",
	"AMADEUS_LSP_DIR":                "directory",
	"AMADEUS_CLAUDE_IMPORT":          "feature switch",
	"AMADEUS_CLAUDE_IMPORT_DIR":      "directory",
	"AMADEUS_WORKER_WORKTREES":       "feature switch",
	"AMADEUS_WORKER_WORKTREE_DIR":    "directory",
	"AMADEUS_SUBAGENT_WAKE":          "feature switch",
	"AMADEUS_MEMORY_REVIEW":          "feature switch",
	"AMADEUS_CHAT_AUTO_RESUME":       "feature switch",
	"AMADEUS_CLI_AUTO_UPDATE":        "feature switch",
	"AMADEUS_BASH_ENV":               "this filter's own mode",
	"AMADEUS_BASH_ENV_ALLOW":         "this filter's own name list",
	"AMADEUS_BASH_SANDBOX":           "the Bash sandbox's mode (off, auto, strict)",
	"AMADEUS_BASH_SANDBOX_PROTECT":   "colon-separated paths the Bash sandbox never lets a command write",
	"AMADEUS_SECRETS_DIR":            "directory that holds secrets, not a secret itself",
	"AMADEUS_BACKUP_DIR":             "directory",
	"AMADEUS_BACKUP_KEEP":            "count",
	"AMADEUS_BACKUP_PREFIX":          "file name prefix",
	"AMADEUS_DASHBOARD_DB_PATH":      "path",
	"AMADEUS_ENVIRONMENT_ID":         "identifier",
	"AMADEUS_ENV_FILE":               "path of the env file, not its content",
	"AMADEUS_HTTP_BIND":              "address",
	"AMADEUS_HTTP_PORT":              "port",
	"AMADEUS_HTTPS_PORT":             "port",
	"AMADEUS_IMAGE_TAG":              "image tag",
	"AMADEUS_OAUTH_GITHUB_CLIENT_ID": "public OAuth client id",
	"AMADEUS_OAUTH_GOOGLE_CLIENT_ID": "public OAuth client id",
	"AMADEUS_OWNER_USERNAME":         "login name",
	"AMADEUS_TASKS_SOURCE":           "source label",
}

// suspiciousWords catch names that look like credentials without matching the
// filter's own rule (CRED, HASH, AUTH...). A name containing one may sit in
// nonSecretNames only through secretLookingButSafe.
var suspiciousWords = []string{"TOKEN", "SECRET", "PASSWORD", "KEY", "PASS", "CRED", "AUTH", "HASH", "PRIVATE", "CERT"}

var secretLookingButSafe = map[string]string{
	"AMADEUS_SECRETS_DIR":            "a directory path; the one deliberate exception in IsSecretName",
	"AMADEUS_OAUTH_GITHUB_CLIENT_ID": "OAuth client ids are public; AUTH here is OAUTH",
	"AMADEUS_OAUTH_GOOGLE_CLIENT_ID": "OAuth client ids are public; AUTH here is OAUTH",
}

func classified(name string) bool {
	return IsSecretName(name) || nonSecretNames[name] != ""
}

func TestNonSecretTableCannotHideACredential(t *testing.T) {
	for name, reason := range nonSecretNames {
		if reason == "" {
			t.Errorf("%s has no reason", name)
		}
		if IsSecretName(name) {
			t.Errorf("%s is listed as non-secret but the filter drops it", name)
		}
		upper := strings.ToUpper(name)
		for _, w := range suspiciousWords {
			if strings.Contains(upper, w) && secretLookingButSafe[name] == "" {
				t.Errorf("%s contains %s: it cannot be non-secret without an entry in secretLookingButSafe", name, w)
			}
		}
	}
	for name := range secretLookingButSafe {
		if nonSecretNames[name] == "" {
			t.Errorf("secretLookingButSafe lists %s which is not in nonSecretNames", name)
		}
	}
}

func repoRoot() string { return filepath.Join("..", "..") }

func walkRepo(t *testing.T, visit func(path string)) {
	t.Helper()
	err := filepath.WalkDir(repoRoot(), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// Runtime data at the repository root (agent workspaces, account
			// homes) holds copies of other checkouts; it is not this code.
			if rel, _ := filepath.Rel(repoRoot(), path); rel == "harness" || rel == "accounts" {
				return fs.SkipDir
			}
			switch d.Name() {
			case "node_modules", ".git", "vendor", ".context", "target", "dist":
				return fs.SkipDir
			}
			return nil
		}
		visit(path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func isProdGo(path string) bool {
	return strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go")
}

func TestEveryAmadeusEnvLiteralIsClassified(t *testing.T) {
	amadeusLiteral := regexp.MustCompile(`^AMADEUS_[A-Z0-9_]+$`)
	fset := token.NewFileSet()
	seen := map[string]string{}
	walkRepo(t, func(path string) {
		if !isProdGo(path) {
			return
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			if s, uerr := strconv.Unquote(lit.Value); uerr == nil && amadeusLiteral.MatchString(s) {
				seen[s] = path
			}
			return true
		})
	})
	if len(seen) == 0 {
		t.Fatal("found no AMADEUS_ literals: the scan is broken")
	}
	for name, path := range seen {
		if !classified(name) {
			t.Errorf("%s (in %s) is neither stripped by the filter nor listed as non-secret: add it to SecretNames if it is a credential, otherwise to nonSecretNames with a reason", name, path)
		}
	}
}

// Launchers, unit files, compose files and env examples define the variables
// the gateway really runs with; Go source alone misses them.
func TestEveryAmadeusNameInDeployFilesIsClassified(t *testing.T) {
	name := regexp.MustCompile(`AMADEUS_[A-Z0-9_]*[A-Z0-9]`)
	seen := map[string]string{}
	scan := func(path string) {
		b, err := os.ReadFile(path)
		if err != nil || len(b) > 2<<20 {
			return
		}
		text := string(b)
		for _, loc := range name.FindAllStringIndex(text, -1) {
			if loc[1] < len(text) && (text[loc[1]] == '_' || text[loc[1]] == '*') {
				continue // prefix or glob such as AMADEUS_OWNER_*
			}
			seen[text[loc[0]:loc[1]]] = path
		}
	}
	walkRepo(t, func(path string) {
		slash := filepath.ToSlash(path)
		if strings.Contains(slash, "/deploy/") && !strings.HasSuffix(slash, "_test.py") && !strings.Contains(slash, "/tests/") {
			scan(path)
		}
	})
	scan(filepath.Join(repoRoot(), "docs", "deploy.md"))
	if len(seen) < 10 {
		t.Fatalf("deploy scan found only %d names: the scan is broken", len(seen))
	}
	var unclassified []string
	for n, path := range seen {
		if !classified(n) {
			unclassified = append(unclassified, n+" (in "+path+")")
		}
	}
	sort.Strings(unclassified)
	for _, u := range unclassified {
		t.Errorf("%s is neither stripped by the filter nor listed as non-secret", u)
	}
}

// execExceptions are the non-test files allowed to call exec.Command or
// exec.CommandContext directly. Everything else goes through
// envfilter.Command / CommandContext, which start the child with the scrubbed
// environment. needsEnv means the file must also assign cmd.Env itself.
var execExceptions = map[string]struct {
	reason   string
	needsEnv bool
}{
	"internal/envfilter/commands.go":                {"the wrapper itself", false},
	"cmd/amadeus/control.go":                        {"runs in the agent's own CLI process, not a gateway child", false},
	"internal/cliexec/antigravity.go":               {"Env built from the CLI allowlist", true},
	"internal/modelcatalog/antigravity.go":          {"Env built from the CLI allowlist", true},
	"internal/cliexec/claude_thinking.go":           {"Env built from the CLI allowlist", true},
	"internal/cliexec/cliexec.go":                   {"Env built from the CLI allowlist", true},
	"internal/cliexec/codex_appserver.go":           {"Env built from the CLI allowlist", true},
	"internal/cliexec/executor_stream.go":           {"Env built from the CLI allowlist", true},
	"internal/cliexec/stream_claude_attachments.go": {"Env built from the CLI allowlist", true},
	"internal/accounts/codexhome.go":                {"Env built from the CLI allowlist", true},
	"internal/providerusage/cli.go":                 {"Env is the account env from cliexec", true},
	"internal/modelcatalog/catalog.go":              {"runCommand gets the allowlisted env; the keychain read uses envfilter.CommandContext", true},
	"internal/mcpclient/stdio.go":                   {"Env is PATH plus the server's own values", true},
	"internal/cliupdate/cliupdate.go":               {"Env cut from an npm allowlist", true},
	"internal/harness/tools/pdftool.go":             {"Env from pdfToolEnv", true},
	"internal/harness/tools/exec.go":                {"the Bash tool: envfilter.Environ by mode", true},
	"internal/mcpexec/exec_windows.go":              {"exec shim started by the CLI child: the environment it was given, as syscall.Exec elsewhere", true},
	"internal/harness/hooks/run.go":                 {"the user's own hooks: envfilter.Environ, as Bash", true},
}

// environExceptions are the files allowed to read os.Environ directly.
var environExceptions = map[string]string{
	"internal/envfilter/envfilter.go":        "the filter reads it to filter it",
	"internal/mcpexec/mcpexec.go":            "exec shim started by the CLI child, which already has the narrow env",
	"internal/cliupdate/cliupdate.go":        "default source for the npm allowlist, which cuts it",
	"internal/harness/sandbox/cage_linux.go": "the cage's launcher becomes the command: its environment is the one the caller already narrowed for it",
	"internal/secretenv/secretenv_unix.go":   "re-executes this very process: it must split the whole environment into secrets and the rest, not start a child",
}

func TestChildProcessesGetAFilteredEnvironment(t *testing.T) {
	fset := token.NewFileSet()
	execFiles := map[string]bool{}
	environFiles := map[string]bool{}
	hasEnvAssign := map[string]bool{}
	walkRepo(t, func(path string) {
		if !isProdGo(path) {
			return
		}
		rel := filepath.ToSlash(strings.TrimPrefix(path, repoRoot()+string(filepath.Separator)))
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return
		}
		execName := ""
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == "os/exec" {
				execName = "exec"
				if imp.Name != nil {
					execName = imp.Name.Name
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				id, ok := x.X.(*ast.Ident)
				if !ok {
					return true
				}
				if execName != "" && id.Name == execName && (x.Sel.Name == "Command" || x.Sel.Name == "CommandContext") {
					execFiles[rel] = true
				}
				if id.Name == "os" && x.Sel.Name == "Environ" {
					environFiles[rel] = true
				}
				if x.Sel.Name == "Env" {
					hasEnvAssign[rel] = true
				}
			}
			return true
		})
	})
	for rel := range execFiles {
		ex, ok := execExceptions[rel]
		if !ok {
			t.Errorf("%s calls exec.Command directly: use envfilter.Command / CommandContext (scrubbed environment), or add a reasoned entry to execExceptions", rel)
			continue
		}
		if ex.needsEnv && !hasEnvAssign[rel] {
			t.Errorf("%s is listed as assigning its own Env (%s) but no Env assignment was found", rel, ex.reason)
		}
	}
	for rel := range execExceptions {
		if !execFiles[rel] {
			t.Errorf("execExceptions lists %s but it no longer calls exec.Command: remove the entry", rel)
		}
	}
	for rel := range environFiles {
		if _, ok := environExceptions[rel]; !ok {
			t.Errorf("%s reads os.Environ() directly: use envfilter.HelperEnviron(), or add a reasoned entry to environExceptions", rel)
		}
	}
	for rel := range environExceptions {
		if !environFiles[rel] {
			t.Errorf("environExceptions lists %s but it no longer reads os.Environ: remove the entry", rel)
		}
	}
}
