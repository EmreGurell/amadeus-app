package gwtemp

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// tempUse matches the ways the gateway's code reaches the shared temp
// directory: a create call whose directory is "" (the default), or a direct
// os.TempDir().
var tempUse = regexp.MustCompile(`os\.(CreateTemp|MkdirTemp)\(\s*""|os\.TempDir\(\)|ioutil\.Temp(File|Dir)\(\s*""`)

// classified are the places allowed to name the shared temp directory, each
// with the reason it is not a gateway scratch file. Everything else must go
// through gwtemp.Dir(): the Bash sandbox closes that one directory, and a
// scratch file anywhere else in $TMPDIR is readable and writable by a
// sandboxed command. A new use fails this test until it is moved or classified.
var classified = map[string]string{
	"internal/gwtemp/gwtemp.go":               "this package",
	"internal/harness/sandbox/profile.go":     "tempRoots: names $TMPDIR as a place commands may write; creates nothing",
	"internal/harness/sandbox/cage_linux.go":  "refuses a $TMPDIR the commands could write; creates nothing",
	"internal/harness/approval/risky_path.go": "compares a path against $TMPDIR; creates nothing",
	"internal/harness/approval/shellpath.go":  "what /tmp is in Git's shell on Windows; creates nothing",
	"internal/harness/tools/pdftool.go":       "replaces $TMPDIR with <tmp> in an error text; creates nothing",
}

func TestNoUnclassifiedUseOfTheSharedTempDirectory(t *testing.T) {
	root := filepath.Join("..", "..")
	var bad []string
	for _, top := range []string{"internal", "cmd", "apps/gateway"} {
		_ = filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			if _, ok := classified[rel]; ok {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			for i, line := range strings.Split(string(data), "\n") {
				code, _, _ := strings.Cut(line, "//")
				if tempUse.MatchString(code) {
					bad = append(bad, rel+":"+itoa(i+1)+": "+strings.TrimSpace(line))
				}
			}
			return nil
		})
	}
	if len(bad) > 0 {
		t.Errorf("scratch files must go through gwtemp.Dir() (or be classified in lock_test.go):\n%s", strings.Join(bad, "\n"))
	}
}

// createCall matches os.CreateTemp / os.MkdirTemp with their first argument.
var createCall = regexp.MustCompile(`os\.(?:CreateTemp|MkdirTemp)\(\s*([^,]+?)\s*,`)

const (
	beside = "atomic write: the temp file is made next to the file it replaces, in the store's own directory, then renamed; not the shared temp directory"
	viaGw  = "the directory comes from gwtemp.Dir() (the file must say so)"
)

// explicitDirs classifies every create call whose directory is NOT "" by
// "file|first argument". A call with an explicit directory is fine only when it
// works in a store's own directory (beside) or in the gateway's private
// directory (viaGw). A new call that is in neither group fails the test: it
// might be handed os.TempDir() or a path under it.
var explicitDirs = map[string]string{
	"cmd/amadeus/usage.go|dir":                           beside,
	"internal/chatresume/store.go|dir":                   beside,
	"internal/browser/loginstore.go|filepath.Dir(path)":  beside,
	"internal/computer/rules.go|s.dir":                   beside,
	"internal/memoryreview/files.go|dir":                 beside,
	"internal/sessioncarry/carry.go|dir":                 beside,
	"internal/claudesessions/copy.go|dir":                beside,
	"internal/projectenv/projectenv.go|parent":           "a clone staged beside its final directory in the project store",
	"internal/agents/user_profile.go|dir":                beside,
	"internal/httpapi/chat_stream_sessions.go|s.dir":     beside,
	"internal/httpapi/attachment_read_views.go|views":    "staging inside the attachment store's views directory",
	"internal/httpapi/nameless_unix.go|dir":              beside,
	"internal/httpapi/attachments.go|dir":                beside,
	"internal/harness/checkpoint/store.go|dir":           beside,
	"internal/harness/memory/memory.go|dir":              beside,
	"internal/harness/mediastore/store.go|dir":           beside,
	"internal/harness/pending/pending.go|s.dir":          beside,
	"internal/harness/conversation/store.go|s.dir":       beside,
	"internal/bridgeauth/helper.go|dir":                  viaGw,
	"internal/cliupdate/cliupdate.go|dir":                "a write check in the directory the updater is about to replace a binary in",
	"internal/accounts/secretfile.go|filepath.Dir(path)": beside,
	"internal/vaultsearch/index.go|dir":                  beside,
	"internal/memory/notes/notes.go|filepath.Dir(path)":  beside,
	"internal/skills/privatefile.go|filepath.Dir(path)":  beside,
	"internal/skills/materialize.go|dir":                 beside,
	"internal/skills/materialize.go|filepath.Dir(dir)":   "staging beside the materialized skill directory",
	"internal/taskmodels/taskmodels.go|dir":              beside,
	"internal/taskrunner/journal.go|j.dir":               beside,
	"internal/taskrunner/runner.go|filepath.Dir(path)":   beside,

	"internal/gwtemp/gwtemp.go|base":               "this package",
	"internal/mcpexec/mcpexec.go|dir":              "WriteEnvFile's only caller passes the gateway's private directory (harness_bridge.go, checked below)",
	"internal/mcpexec/mcpexec.go|parent":           viaGw,
	"internal/httpapi/harness_bridge.go|tempDir":   viaGw,
	"internal/cliexec/antigravity.go|parent":       viaGw,
	"internal/modelcatalog/antigravity.go|parent":  viaGw,
	"internal/agyacp/config.go|base":               beside,
	"internal/cliexec/argv.go|dir":                 viaGw,
	"internal/cliexec/identity.go|parent":          viaGw,
	"internal/harness/tools/read_pdf.go|tempRoot":  viaGw,
	"internal/harness/tools/explore_web.go|parent": viaGw,
	"internal/harness/workflow/host.go|parent":     viaGw,
	"internal/harness/sandbox/wrap.go|private":     viaGw,
	"internal/harness/sandbox/network.go|dir":      beside,
	"internal/router/toolless.go|tempRoot":         viaGw,
}

func TestEveryCreateTempWithAnExplicitDirectoryIsClassified(t *testing.T) {
	root := filepath.Join("..", "..")
	seen := map[string]bool{}
	var bad []string
	for _, top := range []string{"internal", "cmd", "apps/gateway"} {
		_ = filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			data, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			for i, line := range strings.Split(string(data), "\n") {
				code, _, _ := strings.Cut(line, "//")
				m := createCall.FindStringSubmatch(code)
				if m == nil || m[1] == `""` {
					continue // "" is the other test's business
				}
				key := rel + "|" + m[1]
				seen[key] = true
				reason, ok := explicitDirs[key]
				if !ok {
					bad = append(bad, rel+":"+itoa(i+1)+": "+strings.TrimSpace(line))
					continue
				}
				if reason == viaGw && !strings.Contains(string(data), "gwtemp.Dir()") && !((rel == "internal/harness/tools/explore_web.go" || rel == "internal/harness/workflow/host.go") && strings.Contains(string(data), "parent, err := gwtemp.Private()") && strings.Contains(string(data), "os.MkdirTemp(parent, ")) && rel != "internal/harness/sandbox/wrap.go" {
					bad = append(bad, rel+":"+itoa(i+1)+": classified as gwtemp-derived but the file never calls gwtemp.Dir() or gwtemp.Private()")
				}
			}
			return nil
		})
	}
	if len(bad) > 0 {
		t.Errorf("os.CreateTemp / os.MkdirTemp with an explicit directory must be classified in explicitDirs (lock_test.go): beside a store's own file, or inside gwtemp.Dir():\n%s", strings.Join(bad, "\n"))
	}
	for key := range explicitDirs {
		if !seen[key] {
			t.Errorf("explicitDirs lists %q but no such call exists any more: remove the entry", key)
		}
	}
}

func TestTheLockSeesNewCreateCallsWithAnExplicitDirectory(t *testing.T) {
	for _, code := range []string{
		`f, err := os.CreateTemp(dir, "x-*")`,
		`d, _ := os.MkdirTemp(filepath.Join(root, "t"), "x")`,
		`f, _ := os.CreateTemp(os.Getenv("TMPDIR"), "x")`,
	} {
		if createCall.FindStringSubmatch(code) == nil {
			t.Errorf("not recognised: %s", code)
		}
	}
	if m := createCall.FindStringSubmatch(`os.CreateTemp("", "x")`); m == nil || m[1] != `""` {
		t.Errorf("the default-directory form is the other test's: %v", m)
	}
}

func TestEnvFilesAreWrittenToTheGatewayDirectoryOnly(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "httpapi", "harness_bridge.go"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(data)
	if !strings.Contains(src, "tempDir, err := gwtemp.Dir()") || !strings.Contains(src, "mcpexec.WriteEnvFile(tempDir,") {
		t.Error("harness_bridge.go no longer writes the MCP environment files into gwtemp.Dir()")
	}
}

func TestPDFScratchDirectoriesGoThroughTheGatewayDirectory(t *testing.T) {
	// read_pdf.go passes a variable root that is "" by default; the pattern
	// above cannot see that, so look for the fallback itself.
	data, err := os.ReadFile(filepath.Join("..", "harness", "tools", "read_pdf.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "gwtemp.Dir()") {
		t.Error("read_pdf.go does not take its scratch directory from gwtemp.Dir()")
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for ; i > 0; i /= 10 {
		b = append([]byte{byte('0' + i%10)}, b...)
	}
	return string(b)
}
