package skills

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteCodexProfileStdioWithEnv(t *testing.T) {
	dir := t.TempDir()
	skill := Skill{
		ID:   "mcp-a",
		Type: "mcp",
		Connection: map[string]any{
			"transport": "stdio",
			"command":   "npx",
			"args":      []any{"-y", "@some/server"},
			"env":       map[string]any{"API_KEY": "secret123"},
		},
	}

	if err := writeTestCodexProfile(t, "hera", []Skill{skill}, dir, CodexAllowed{}); err != nil {
		t.Fatalf("WriteCodexProfile: %v", err)
	}

	content, err := os.ReadFile(filepath.Join(dir, "hera.config.toml"))
	if err != nil {
		t.Fatalf("read profile: %v", err)
	}
	got := string(content)

	want := "[mcp_servers.mcp-a]\n" +
		"command = \"npx\"\n" +
		"args = [\"-y\", \"@some/server\"]\n" +
		"\n[mcp_servers.mcp-a.env]\n" +
		"API_KEY = \"secret123\"\n\n"
	if got != want {
		t.Fatalf("profile content =\n%s\nwant\n%s", got, want)
	}
}

func TestWriteCodexProfileMultipleSkillsDeterministicOrder(t *testing.T) {
	dir := t.TempDir()
	skillA := Skill{ID: "a", Type: "mcp", Connection: map[string]any{"transport": "stdio", "command": "npx"}}
	skillB := Skill{ID: "b", Type: "mcp", Connection: map[string]any{"transport": "stdio", "command": "npx"}}

	if err := writeTestCodexProfile(t, "hera", []Skill{skillA, skillB}, dir, CodexAllowed{}); err != nil {
		t.Fatalf("WriteCodexProfile: %v", err)
	}
	content1, _ := os.ReadFile(filepath.Join(dir, "hera.config.toml"))

	if err := writeTestCodexProfile(t, "hera", []Skill{skillA, skillB}, dir, CodexAllowed{}); err != nil {
		t.Fatalf("WriteCodexProfile (2nd): %v", err)
	}
	content2, _ := os.ReadFile(filepath.Join(dir, "hera.config.toml"))

	if string(content1) != string(content2) {
		t.Fatalf("non-deterministic output across two identical calls:\n%s\nvs\n%s", content1, content2)
	}
}

func TestWriteCodexProfileSkipsHTTPTransport(t *testing.T) {
	dir := t.TempDir()
	skill := Skill{
		ID:   "http-skill",
		Type: "mcp",
		Connection: map[string]any{
			"transport": "http",
			"url":       "https://example.com",
		},
	}

	if err := writeTestCodexProfile(t, "hera", []Skill{skill}, dir, CodexAllowed{}); err != nil {
		t.Fatalf("WriteCodexProfile: %v", err)
	}

	content, err := os.ReadFile(filepath.Join(dir, "hera.config.toml"))
	if err != nil {
		t.Fatalf("read profile: %v", err)
	}
	if len(content) != 0 {
		t.Fatalf("profile content = %q, want empty (http transport not yet supported)", content)
	}
}

func TestWriteCodexProfileEmptyWhenNoMCPSkills(t *testing.T) {
	dir := t.TempDir()

	if err := writeTestCodexProfile(t, "hera", nil, dir, CodexAllowed{}); err != nil {
		t.Fatalf("WriteCodexProfile: %v", err)
	}

	content, err := os.ReadFile(filepath.Join(dir, "hera.config.toml"))
	if err != nil {
		t.Fatalf("read profile: %v", err)
	}
	if len(content) != 0 {
		t.Fatalf("profile content = %q, want empty", content)
	}
}

func TestCodexMCPConfigApprovesOnlyExplicitReadAutoTools(t *testing.T) {
	skill := Skill{
		ID:   "mcp-a",
		Type: "mcp",
		Connection: map[string]any{
			"transport": "stdio",
			"command":   "npx",
		},
		MCPPolicy: &MCPPolicy{
			Version:  1,
			Revision: "fixture",
			Servers: map[string]MCPServerRules{
				"stdio": {
					Default: MCPToolRule{Effect: "read", Approval: "prompt"},
					Tools: map[string]MCPToolRule{
						"read_auto":    {Effect: "read", Approval: "auto"},
						"write_auto":   {Effect: "write", Approval: "auto"},
						"unknown_auto": {Effect: "unknown", Approval: "auto"},
						"prompt_read":  {Effect: "read", Approval: "prompt"},
					},
				},
				"mcp-a": {
					Default: MCPToolRule{Effect: "unknown", Approval: "prompt"},
					Tools: map[string]MCPToolRule{
						"wrong_server": {Effect: "read", Approval: "auto"},
					},
				},
				"http": {
					Default: MCPToolRule{Effect: "unknown", Approval: "prompt"},
					Tools: map[string]MCPToolRule{
						"wrong_transport": {Effect: "read", Approval: "auto"},
					},
				},
			},
		},
	}

	servers := CodexMCPServerConfigs([]Skill{skill})
	if len(servers) != 1 || strings.Join(servers[0].AutoApproveTools, ",") != "read_auto" {
		t.Fatalf("auto-approved tools = %+v, want only read_auto from the stdio policy", servers)
	}
	args, err := CodexMCPServerConfigArgs(servers[0].ID, servers[0].Command, servers[0].Args, servers[0].AutoApproveTools...)
	if err != nil {
		t.Fatalf("CodexMCPServerConfigArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, `mcp_servers.mcp-a.tools.read_auto.approval_mode="approve"`) {
		t.Fatalf("Codex args = %s, missing per-tool approval", joined)
	}
	for _, absent := range []string{
		".default_tools_approval_mode", "tools.write_auto.approval_mode", "tools.unknown_auto.approval_mode",
		"tools.prompt_read.approval_mode", "tools.wrong_server.approval_mode", "tools.wrong_transport.approval_mode",
	} {
		if strings.Contains(joined, absent) {
			t.Fatalf("Codex args = %s, unexpectedly contains %s", joined, absent)
		}
	}

	skill.MCPPolicy = nil
	servers = CodexMCPServerConfigs([]Skill{skill})
	if len(servers) != 1 || len(servers[0].AutoApproveTools) != 0 {
		t.Fatalf("nil policy auto-approved tools = %+v, want none", servers)
	}
}

func TestWriteCodexProfileWritesPerToolApprovalOnly(t *testing.T) {
	dir := t.TempDir()
	skill := Skill{
		ID:   "mcp-a",
		Type: "mcp",
		Connection: map[string]any{
			"transport": "stdio",
			"command":   "npx",
		},
		MCPPolicy: &MCPPolicy{
			Version:  1,
			Revision: "fixture",
			Servers: map[string]MCPServerRules{
				"stdio": {
					Default: MCPToolRule{Effect: "unknown", Approval: "prompt"},
					Tools: map[string]MCPToolRule{
						"read_auto":  {Effect: "read", Approval: "auto"},
						"write_auto": {Effect: "write", Approval: "auto"},
					},
				},
			},
		},
	}
	if err := writeTestCodexProfile(t, "hera", []Skill{skill}, dir, CodexAllowed{}); err != nil {
		t.Fatalf("WriteCodexProfile: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(dir, "hera.config.toml"))
	if err != nil {
		t.Fatalf("read profile: %v", err)
	}
	got := string(content)
	if !strings.Contains(got, "[mcp_servers.mcp-a.tools.read_auto]\napproval_mode = \"approve\"") {
		t.Fatalf("profile = %s, missing per-tool approval", got)
	}
	for _, absent := range []string{"default_tools_approval_mode", "tools.write_auto.approval_mode"} {
		if strings.Contains(got, absent) {
			t.Fatalf("profile = %s, unexpectedly contains %s", got, absent)
		}
	}
}

func TestWriteCodexProfileOverwritesStaleContent(t *testing.T) {
	dir := t.TempDir()
	skillA := Skill{ID: "a", Type: "mcp", Connection: map[string]any{"transport": "stdio", "command": "npx"}}

	if err := writeTestCodexProfile(t, "hera", []Skill{skillA}, dir, CodexAllowed{}); err != nil {
		t.Fatalf("WriteCodexProfile: %v", err)
	}
	// Skill removed - regenerating with an empty list must wipe the stale block.
	if err := writeTestCodexProfile(t, "hera", nil, dir, CodexAllowed{}); err != nil {
		t.Fatalf("WriteCodexProfile (empty): %v", err)
	}

	content, err := os.ReadFile(filepath.Join(dir, "hera.config.toml"))
	if err != nil {
		t.Fatalf("read profile: %v", err)
	}
	if len(content) != 0 {
		t.Fatalf("profile content = %q, want empty (stale skill-a block left behind)", content)
	}
}

// TestWriteCodexProfileDisablesUnassignedAccountResources covers 3a-2
// (Amadeus#24): the profile is the agent's complete layer on the account -
// every server/plugin the account's config.toml declares and every skill
// directory under $CODEX_HOME/skills that the agent was not assigned gets
// enabled = false, while assigned ones are left alone. The three forms
// were verified live in the profile layer on 2026-09-16 (`codex --profile
// <agent> mcp list`, `codex debug prompt-input`).
func TestWriteCodexProfileDisablesUnassignedAccountResources(t *testing.T) {
	dir := t.TempDir()
	config := `model = "gpt-5.6-sol"

[mcp_servers.personal]
command = "npx"
args = ["-y", "@me/server"]

[mcp_servers.personal.env]
TOKEN = "x"

[mcp_servers."quoted-name"]
command = "x"

[plugins."probe@probemkt"]
enabled = true

[plugins."other@probemkt"]
enabled = true
`
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(config), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	for _, name := range []string{"mine", "theirs", ".system", "no-skill-file"} {
		if err := os.MkdirAll(filepath.Join(dir, "skills", name), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if name == "no-skill-file" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, "skills", name, "SKILL.md"), []byte("---\nname: "+name+"\n---\n"), 0o644); err != nil {
			t.Fatalf("write SKILL.md: %v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "skills", "stray-file"), nil, 0o644); err != nil {
		t.Fatalf("write stray: %v", err)
	}
	assigned := Skill{ID: "assigned-mcp", Type: "mcp", Connection: map[string]any{"transport": "stdio", "command": "npx"}}

	if err := writeTestCodexProfile(t, "hera", []Skill{assigned}, dir, CodexAllowed{PluginIDs: []string{"probe@probemkt"}, SkillNames: []string{"mine"}}); err != nil {
		t.Fatalf("WriteCodexProfile: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(dir, "hera.config.toml"))
	if err != nil {
		t.Fatalf("read profile: %v", err)
	}
	got := string(content)

	for _, want := range []string{
		"[mcp_servers.assigned-mcp]\ncommand = \"npx\"",
		"[mcp_servers.\"personal\"]\nenabled = false",
		"[mcp_servers.\"quoted-name\"]\nenabled = false",
		"[plugins.\"other@probemkt\"]\nenabled = false",
		"[[skills.config]]\npath = \"" + filepath.Join(dir, "skills", "theirs", "SKILL.md") + "\"\nenabled = false",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("profile missing %q:\n%s", want, got)
		}
	}
	for _, absent := range []string{
		"[mcp_servers.\"personal.env\"]",
		"[plugins.\"probe@probemkt\"]",
		filepath.Join(dir, "skills", "mine"),
		filepath.Join(dir, "skills", ".system"),
		"no-skill-file",
		"stray-file",
	} {
		if strings.Contains(got, absent) {
			t.Fatalf("profile must not contain %q:\n%s", absent, got)
		}
	}
}

// TestWriteCodexProfileRefusesAssignedNameCollision: sixth codex review -
// codex merges the profile over the account config field by field, so an
// account server named like an assigned skill id would leak its env /
// timeouts / enabled=false into the assignment. Refused instead.
func TestWriteCodexProfileRefusesAssignedNameCollision(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[mcp_servers.assigned-mcp]\ncommand = \"personal\"\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	assigned := Skill{ID: "assigned-mcp", Type: "mcp", Connection: map[string]any{"transport": "stdio", "command": "npx"}}
	err := writeTestCodexProfile(t, "hera", []Skill{assigned}, dir, CodexAllowed{})
	if !errors.Is(err, ErrCodexProfile) || !strings.Contains(err.Error(), "collides") {
		t.Fatalf("err = %v, want ErrCodexProfile naming the collision", err)
	}
}

// TestWriteCodexProfileSkillsDirUnreadableFails: an unreadable skills dir
// is not an empty one.
func TestWriteCodexProfileSkillsDirUnreadableFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	skillsDir := filepath.Join(dir, "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Chmod(skillsDir, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(skillsDir, 0o755) })
	if err := writeTestCodexProfile(t, "hera", nil, dir, CodexAllowed{}); !errors.Is(err, ErrCodexProfile) {
		t.Fatalf("err = %v, want ErrCodexProfile", err)
	}
}

// TestWriteCodexProfileWithoutAccountConfig: an account whose CODEX_HOME has
// no config.toml (or skills dir) yet is simply empty - not an error, and the
// profile still gets written so --profile has something to select.
func TestWriteCodexProfileWithoutAccountConfig(t *testing.T) {
	dir := t.TempDir()
	if err := writeTestCodexProfile(t, "hera", nil, dir, CodexAllowed{}); err != nil {
		t.Fatalf("WriteCodexProfile: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "hera.config.toml")); err != nil {
		t.Fatalf("profile not written: %v", err)
	}
}

// TestWriteCodexProfileRefusesUnscannableConfig: codex review (gpt-5.6-sol)
// - the bare [mcp_servers] section and the top-level inline table are
// valid TOML the header scan would miss, so they are refused as
// ErrCodexProfile instead of half-read.
func TestWriteCodexProfileRefusesUnscannableConfig(t *testing.T) {
	for _, config := range []string{
		"[mcp_servers]\npersonal = { command = \"x\" }\n",
		"mcp_servers = { personal = { command = \"x\" } }\n",
		"[plugins]\n\"a@b\" = { enabled = true }\n",
		"plugins = { }\n",
		"mcp_servers.personal.command = \"x\"\n",
		"plugins.\"a@b\".enabled = true\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(config), 0o644); err != nil {
			t.Fatalf("write config: %v", err)
		}
		err := writeTestCodexProfile(t, "hera", nil, dir, CodexAllowed{})
		if !errors.Is(err, ErrCodexProfile) || !errors.Is(err, ErrCodexConfigUnscannable) {
			t.Fatalf("config %q: err = %v, want ErrCodexProfile wrapping ErrCodexConfigUnscannable", config, err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, "hera.config.toml")); statErr == nil {
			t.Fatalf("config %q: a profile must not be written when the account cannot be scanned", config)
		}
	}
	// The sub-table codex itself writes is not the bare section.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[mcp_servers.x]\ncommand = \"a\"\n[mcp_servers.x.env]\nK = \"v\"\n"), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := writeTestCodexProfile(t, "hera", nil, dir, CodexAllowed{}); err != nil {
		t.Fatalf("header form must scan: %v", err)
	}
}

// TestCodexProfileNameEncodesNonSlugIDs: the agent contract lets an id be
// free text, so instead of refusing such agents on every codex turn the
// name is encoded deterministically; slug ids stay themselves.
func TestCodexProfileNameEncodesNonSlugIDs(t *testing.T) {
	if got := CodexProfileName("qa-agent_2"); got != "qa-agent_2" {
		t.Fatalf("slug id changed: %q", got)
	}
	seen := map[string]string{}
	for _, id := range []string{"qa.agent", "qa agent", "a@b", "../x", "x/y", "ajan ü", "qa_agent"} {
		got := CodexProfileName(id)
		if got == "" || !codexProfileNamePattern.MatchString(got) {
			t.Fatalf("id %q -> %q is not a valid profile name", id, got)
		}
		if got != CodexProfileName(id) {
			t.Fatalf("id %q not deterministic", id)
		}
		if prev, dup := seen[got]; dup {
			t.Fatalf("ids %q and %q collide on %q", prev, id, got)
		}
		seen[got] = id
	}
	// qa.agent and qa agent both sanitize to qa_agent - the hash suffix
	// keeps them (and a real "qa_agent") apart.
	if CodexProfileName("qa.agent") == CodexProfileName("qa_agent") {
		t.Fatal("sanitized collision not disambiguated")
	}
	long := strings.Repeat("a", 300)
	if got := CodexProfileName(long); len(got) > codexProfileStemMax+9 || !codexProfileNamePattern.MatchString(got) || got == CodexProfileName(long+"b") {
		t.Fatalf("long id -> %q (len %d): want truncated stem + hash, distinct per id", got, len(got))
	}
	dir := t.TempDir()
	if err := writeTestCodexProfile(t, long, nil, dir, CodexAllowed{}); err != nil {
		t.Fatalf("WriteCodexProfile(long id): %v", err)
	}
	if err := writeTestCodexProfile(t, "qa.agent", nil, dir, CodexAllowed{}); err != nil {
		t.Fatalf("WriteCodexProfile: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, CodexProfileName("qa.agent")+".config.toml")); err != nil {
		t.Fatalf("profile not written under the encoded name: %v", err)
	}
	if err := writeTestCodexProfile(t, "", nil, dir, CodexAllowed{}); !errors.Is(err, ErrCodexProfile) {
		t.Fatalf("empty id: err = %v, want ErrCodexProfile", err)
	}
}

// TestScanCodexConfigHeaderShapes: quoted keys may carry dots and '@'
// (`[mcp_servers."company.github"]` is what a hand-written config looks
// like, codex review 3a-2), bare keys are slugs, sub-tables of either form
// are skipped, and any other [mcp_servers.…] header is refused rather than
// silently dropped.
func TestScanCodexConfigHeaderShapes(t *testing.T) {
	dir := t.TempDir()
	config := `[mcp_servers."company.github"]
command = "x"

[mcp_servers."company.github".env]
TOKEN = "t"

[mcp_servers.plain-one] # comment
command = "y"

[mcp_servers.plain-one.env]
K = "v"

[plugins."a@b"]
enabled = true

[plugins.bareplugin]
enabled = true
`
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(config), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	servers, plugins, err := scanCodexConfig(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if !equalStrings(servers, []string{"company.github", "plain-one"}) || !equalStrings(plugins, []string{"a@b", "bareplugin"}) {
		t.Fatalf("servers = %v, plugins = %v", servers, plugins)
	}
	// A sub-table alone still declares its parent.
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[mcp_servers.only-sub.env]\nK = \"v\"\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if servers, _, err := scanCodexConfig(filepath.Join(dir, "config.toml")); err != nil || !equalStrings(servers, []string{"only-sub"}) {
		t.Fatalf("sub-table only: servers = %v, err = %v, want [only-sub]", servers, err)
	}
	for _, bad := range []string{
		"[\"mcp_servers\".personal]\n",
		"[\"mcp\\u005fservers\".personal]\n",
		"\"mcp\\u005fservers\".personal.command = \"x\"\n",
		"['mcp_servers'.personal]\n",
		"\"mcp_servers\".personal.command = \"x\"\n",
		"[ 'plugins'.\"a@b\" ]\n",
		"[mcp_servers.\"per\\u0073onal\"]\n",
		"[mcp_servers.\"per\\u0073onal\".env]\n",
		"[mcp_servers.'single']\n",
		"[plugins.\"x\" ]extra\n",
		"[mcp_servers.\"unterminated]\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(bad), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		_, _, err := scanCodexConfig(filepath.Join(dir, "config.toml"))
		if !errors.Is(err, ErrCodexConfigUnscannable) {
			t.Fatalf("header %q: err = %v, want ErrCodexConfigUnscannable", bad, err)
		}
		if strings.Contains(err.Error(), strings.TrimSpace(bad)) {
			t.Fatalf("error must not echo the config line (may hold a credential): %v", err)
		}
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestWriteCodexProfileConcurrentSameAgent: two turns of one agent on one
// account racing the same profile must both succeed (unique temp files).
func TestWriteCodexProfileConcurrentSameAgent(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	userHomeDir := func() (string, error) { return home, nil }
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		go func() { errs <- writeCodexProfile("hera", nil, dir, CodexAllowed{}, userHomeDir) }()
	}
	for i := 0; i < 20; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent WriteCodexProfile: %v", err)
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

// TestWriteCodexProfileRefusesControlCharacters: %q would emit escapes TOML
// does not know (\x..), so a name/path with a control character is refused
// rather than written into a profile codex would fail to parse.
func TestWriteCodexProfileRefusesControlCharacters(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[mcp_servers.\"bad\x01name\"]\ncommand = \"x\"\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := writeTestCodexProfile(t, "hera", nil, dir, CodexAllowed{}); !errors.Is(err, ErrCodexProfile) {
		t.Fatalf("err = %v, want ErrCodexProfile", err)
	}
	if q, err := tomlString(`plain "quoted" back\slash ünïcode`); err != nil || q != `"plain \"quoted\" back\\slash ünïcode"` {
		t.Fatalf("tomlString = %q, %v", q, err)
	}
	for _, bad := range []string{"bad\xffname", "caf\xe9", "\xed\xa0\x80", "tab\there", "del\x7f"} {
		if q, err := tomlString(bad); err == nil {
			t.Fatalf("tomlString(%q) = %q, want error (would need a \\x escape TOML lacks)", bad, q)
		}
	}
	// End to end: a skills directory whose name is not valid UTF-8 must
	// fail the profile, not land in it as \x.. bytes.
	dir2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir2, "skills", "bad\xffskill"), 0o755); err != nil {
		t.Skipf("filesystem refuses invalid UTF-8 names: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir2, "skills", "bad\xffskill", "SKILL.md"), []byte("x"), 0o644); err != nil {
		t.Skipf("filesystem refuses invalid UTF-8 names: %v", err)
	}
	if err := writeTestCodexProfile(t, "hera", nil, dir2, CodexAllowed{}); !errors.Is(err, ErrCodexProfile) {
		t.Fatalf("invalid UTF-8 skill dir: err = %v, want ErrCodexProfile", err)
	}
}

func TestWriteCodexProfileDisablesPersonalSkillsFromInjectedHome(t *testing.T) {
	home, codexHome := t.TempDir(), t.TempDir()
	skillPath := filepath.Join(home, ".agents", "skills", "personal", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillPath, []byte("---\nname: personal\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeCodexProfile("hera", nil, codexHome, CodexAllowed{SkillNames: []string{"personal"}}, func() (string, error) { return home, nil }); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(codexHome, "hera.config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	want := "[[skills.config]]\npath = \"" + skillPath + "\"\nenabled = false\n\n"
	if string(content) != want {
		t.Fatal("profile must disable exactly the skill in the injected home, even if its name is assigned")
	}
}

func writeTestCodexProfile(t *testing.T, agentID string, mcpSkills []Skill, codexHome string, allowed CodexAllowed) error {
	t.Helper()
	home := t.TempDir()
	return writeCodexProfile(agentID, mcpSkills, codexHome, allowed, func() (string, error) { return home, nil })
}
