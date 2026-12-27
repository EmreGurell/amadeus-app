package skills

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// ErrCodexProfile wraps every failure to produce an agent's codex profile.
// Since 3a-2 that profile IS the isolation boundary on the account, so a
// router that cannot (re)write it must not run the candidate at all - a
// stale profile could still authorise a since-removed resource, and a
// missing one lets codex run on the account's bare config.
var ErrCodexProfile = errors.New("skills: codex profile")

// ErrCodexConfigUnscannable is returned (wrapped in ErrCodexProfile) when
// the account's config.toml declares servers or plugins in a TOML shape
// scanCodexConfig does not read - the bare [mcp_servers]/[plugins] section
// with inline or dotted entries, a top-level inline table, or top-level
// dotted keys (`mcp_servers.personal.command = "x"`). Those are
// valid TOML that codex accepts, so a scanner that silently missed them
// would leave the resource enabled; refusing the turn is the honest
// answer until a TOML parser is worth its dependency.
var ErrCodexConfigUnscannable = errors.New("account config.toml declares mcp_servers/plugins in an inline or dotted form Amadeus does not scan; use [mcp_servers.<name>] / [plugins.\"<id>\"] tables")

// codexProfileNamePattern is what `codex --profile <name>` accepts as a
// file stem for $CODEX_HOME/<name>.config.toml.
var codexProfileNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

var codexProfileUnsafe = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

var codexMCPConfigKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// CodexProfileName maps an agent id to the profile name every codex turn
// of that agent selects with --profile and WriteCodexProfile writes. A
// slug id is used as-is. Anything else the agent contract allows (dots,
// spaces, '@', unicode, path separators - the id is free text in the
// dashboard) is encoded deterministically as <sanitized>-<8 hex of
// sha256(id)>, so two ids that sanitize alike still get distinct
// profiles and nothing ever reaches the CLI or filepath.Join unchecked.
// Router (withIsolation) and provisioning must agree on this name, which
// is why it lives here and nowhere else.
func CodexProfileName(agentID string) string {
	if codexProfileNamePattern.MatchString(agentID) && len(agentID) <= codexProfileStemMax {
		return agentID
	}
	sum := sha256.Sum256([]byte(agentID))
	stem := strings.Trim(codexProfileUnsafe.ReplaceAllString(agentID, "_"), "_")
	if len(stem) > codexProfileStemMax {
		stem = strings.TrimRight(stem[:codexProfileStemMax], "_-")
	}
	if stem == "" {
		stem = "agent"
	}
	return stem + "-" + hex.EncodeToString(sum[:4])
}

// codexProfileStemMax keeps "<stem>-<hash>.config.toml" (plus CreateTemp's
// ".…*.tmp" wrapping) well under the 255-byte filename limit; the agent
// contract does not cap id length.
const codexProfileStemMax = 96

// CodexAllowed names what an agent is assigned on one account beyond its
// mcp-type skills: the codex plugin ids ("<name>@<marketplace>", as
// InstallCodexPlugin returns them) and the authored skill directory names
// (canonicalSkillDocument's frontmatter name, the directory
// ProvisionCodexAuthoredSkill writes under $CODEX_HOME/skills). Everything
// else the account carries is disabled in the profile.
type CodexAllowed struct {
	PluginIDs  []string
	SkillNames []string
}

// WriteCodexProfile generates and writes the codex `--profile` config layer
// for one agent on one account: $CODEX_HOME/<agentID>.config.toml. Since
// 3a-2 (Amadeus#24) it is the agent's COMPLETE resource layer on that
// account, not just its additions:
//
//   - a [mcp_servers.<skillID>] block per assigned type=mcp skill. Schema
//     verified live against a real ~/.codex/config.toml (2026-08-23): stdio
//     servers use top-level command/args plus a NESTED
//     [mcp_servers.<name>.env] sub-table (not an inline map).
//   - [mcp_servers.<name>] enabled = false for every server the account's
//     own config.toml declares that is not an assigned skill.
//   - [plugins."<id>"] enabled = false for every plugin config.toml
//     registers that is not in allowed.PluginIDs. codex records every
//     `plugin add` (Amadeus's own included) at the ACCOUNT level, so without
//     this an agent sees every other agent's plugins on the same account.
//   - [[skills.config]] path = <dir>/SKILL.md, enabled = false for every
//     skill directory under $CODEX_HOME/skills (bar codex's .system cache)
//     that is not in allowed.SkillNames, and for every one under the
//     user's own ~/.agents/skills - a User-scope root codex also scans.
//     The path selector matches the SKILL.md file, not its directory
//     (measured 2026-09-16: the directory form was silently ignored). Path
//     rather than name so a same-named project-scope skill is untouched.
//
// Why the profile and not a flag: `codex exec --ignore-user-config` drops
// the profile layer as well (measured 2026-09-16 with a real stdio MCP
// server: base+profile served both servers, --ignore-user-config served
// none), and a `-c mcp_servers={}` override merges as a no-op. Per-entry
// enabled=false in the profile layer is what actually works - all three
// forms verified the same day with `codex --profile <agent> mcp list` and
// `codex debug prompt-input`. Project-scope roots (./.codex, repo
// .agents/skills) are left alone on purpose, same call as claude's
// --setting-sources project.
//
// http-transport skills are skipped here - a known gap, not silently
// dropped without a trace: codex's http mcp servers reference an OS env var
// NAME for the bearer token (--bearer-token-env-var), not an embedded
// value, so wiring that needs cliexec-level per-account env injection
// (setting that named var when the subprocess launches), which doesn't
// exist yet. stdio is unaffected.
//
// Called just-in-time from router.Route (not on assign/unassign) - always
// regenerated from the agent's CURRENT assignments, so there is no
// separate cleanup path to keep in sync. Atomic write (temp + rename), same
// pattern as internal/agents.SaveCache.
func WriteCodexProfile(agentID string, mcpSkills []Skill, codexHome string, allowed CodexAllowed) error {
	return writeCodexProfile(agentID, mcpSkills, codexHome, allowed, os.UserHomeDir)
}

// writeCodexProfile keeps home discovery explicit so tests never inventory the
// developer's personal skills. Production still resolves the OS user home.
func writeCodexProfile(agentID string, mcpSkills []Skill, codexHome string, allowed CodexAllowed, userHomeDir func() (string, error)) error {
	if agentID == "" {
		return fmt.Errorf("%w: empty agent id", ErrCodexProfile)
	}
	var out []byte
	assignedServers := map[string]bool{}
	for _, s := range mcpSkills {
		if s.Type != "mcp" {
			continue
		}
		block, ok, err := renderMCPServerBlock(s)
		if err != nil {
			return fmt.Errorf("%w: render MCP server %q: %w", ErrCodexProfile, s.ID, err)
		}
		if !ok {
			continue
		}
		assignedServers[s.ID] = true
		out = append(out, block...)
	}

	accountServers, accountPlugins, err := scanCodexConfig(filepath.Join(codexHome, "config.toml"))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCodexProfile, err)
	}
	quoted := func(v string) (string, error) {
		q, err := tomlString(v)
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrCodexProfile, err)
		}
		return q, nil
	}
	for _, name := range accountServers {
		if assignedServers[name] {
			// codex merges profile over base FIELD by field, so the block
			// rendered above would inherit the account entry's env,
			// timeouts or enabled=false - a personal secret reaching the
			// assigned server, or the assignment silently disabled. Refuse
			// rather than guess (codex review, 3a-2).
			return fmt.Errorf("%w: account config.toml already declares mcp server %q, which collides with an assigned skill id; rename one of them", ErrCodexProfile, name)
		}
		q, err := quoted(name)
		if err != nil {
			return err
		}
		out = fmt.Appendf(out, "[mcp_servers.%s]\nenabled = false\n\n", q)
	}
	allowedPlugins := toSet(allowed.PluginIDs)
	for _, id := range accountPlugins {
		if allowedPlugins[id] {
			continue
		}
		q, err := quoted(id)
		if err != nil {
			return err
		}
		out = fmt.Appendf(out, "[plugins.%s]\nenabled = false\n\n", q)
	}
	unassigned, err := codexUnassignedSkills([]string{codexHome}, allowed.SkillNames, userHomeDir, unassignedSkillDirs)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCodexProfile, err)
	}
	for _, dir := range unassigned {
		q, err := quoted(dir)
		if err != nil {
			return err
		}
		out = fmt.Appendf(out, "[[skills.config]]\npath = %s\nenabled = false\n\n", q)
	}

	// Unique temp file per call: two concurrent turns of the same agent on
	// the same account (a room dispatch racing a direct chat) each write
	// their own file and the last rename wins - identical content either
	// way. A shared "<path>.tmp" made the loser fail with ENOENT after the
	// winner's rename and skip the candidate (codex review, 3a-2).
	path := filepath.Join(codexHome, CodexProfileName(agentID)+".config.toml")
	// Owner-only from the first byte: [mcp_servers.<id>.env] carries
	// resolved secret values. Codex reads it as this same user.
	if err := writePrivateFile(path, "."+filepath.Base(path)+".*.tmp", out); err != nil {
		return fmt.Errorf("%w: write %s: %w", ErrCodexProfile, path, err)
	}
	return nil
}

var (
	// A server/plugin table header: bare key or quoted key, nothing else
	// on the line.
	// A quoted key may carry dots, '@', anything but a quote or a
	// backslash: TOML decodes escapes in basic strings, so a key with one
	// ("per\u0073onal") would need decoding to name the right table - it
	// falls through to codexUnscannable instead.
	codexMCPHeader    = regexp.MustCompile(`^\[mcp_servers\.(?:"([^"\\]+)"|([A-Za-z0-9_-]+))\]\s*(?:#.*)?$`)
	codexPluginHeader = regexp.MustCompile(`^\[plugins\.(?:"([^"\\]+)"|([A-Za-z0-9_-]+))\]\s*(?:#.*)?$`)
	// A sub-table of one server/plugin ([mcp_servers.x.env],
	// [mcp_servers."a.b".env]). Its parent is recorded too: TOML declares
	// the parent table implicitly, so a config with only
	// [mcp_servers.x.env] still names a server x that must be disabled.
	codexSubTable = regexp.MustCompile(`^\[(mcp_servers|plugins)\.(?:"([^"\\]+)"|([A-Za-z0-9_-]+))\.`)
	// Every other line that starts a server/plugin declaration is a shape
	// the header scan would silently miss - refused instead: the bare
	// section, top-level inline tables, top-level dotted keys, quoted root
	// keys (`["mcp_servers".x]`, `'plugins'.x = ...`), any basic-quoted
	// root key carrying a backslash escape (`["mcp\u005fservers".x]`
	// decodes to mcp_servers under TOML rules and no regex can tell), and
	// any [mcp_servers.…]/[plugins.…] header the two patterns above did
	// not take.
	codexUnscannable = regexp.MustCompile(`^(\[\s*(mcp_servers|plugins)\s*[\].]|(mcp_servers|plugins)\s*[=.]|\[?\s*['"](mcp_servers|plugins)['"]|\[?\s*"[^"]*\\)`)
)

// scanCodexConfig lists the mcp server names and plugin ids the account's
// config.toml declares, by table header only - the profile never needs
// their contents, just their names to disable. Sub-tables
// ([mcp_servers.x.env]) are not matched. A missing file is an empty
// account, not an error. Deliberately not a TOML parser: the only shapes
// codex itself writes for these two tables are exactly these headers
// (verified on real config.toml files, 2026-09-16), and a dependency was
// not worth two regexes - but a hand-edited file using the bare-section or
// inline-table forms is refused (ErrCodexConfigUnscannable) rather than
// half-read.
func scanCodexConfig(path string) (servers, plugins []string, err error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("skills: read codex config %s: %w", path, err)
	}
	defer f.Close()
	seenServer, seenPlugin := map[string]bool{}, map[string]bool{}
	addServer := func(name string) {
		if !seenServer[name] {
			seenServer[name] = true
			servers = append(servers, name)
		}
	}
	addPlugin := func(id string) {
		if !seenPlugin[id] {
			seenPlugin[id] = true
			plugins = append(plugins, id)
		}
	}
	sc := bufio.NewScanner(f)
	for lineNo := 1; sc.Scan(); lineNo++ {
		line := strings.TrimSpace(sc.Text())
		if m := codexMCPHeader.FindStringSubmatch(line); m != nil {
			addServer(m[1] + m[2])
		} else if m := codexPluginHeader.FindStringSubmatch(line); m != nil {
			addPlugin(m[1] + m[2])
		} else if m := codexSubTable.FindStringSubmatch(line); m != nil {
			if m[1] == "mcp_servers" {
				addServer(m[2] + m[3])
			} else {
				addPlugin(m[2] + m[3])
			}
		} else if codexUnscannable.MatchString(line) {
			// File and line number only - the line itself may carry a
			// credential (`mcp_servers.x.env.TOKEN = "..."`), and this error
			// reaches the gateway log.
			return nil, nil, fmt.Errorf("%w (%s:%d)", ErrCodexConfigUnscannable, path, lineNo)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, nil, fmt.Errorf("skills: scan codex config %s: %w", path, err)
	}
	return servers, plugins, nil
}

// codexUnassignedSkills is the one inventory behind both isolation outputs -
// the profile's [[skills.config]] blocks and the bridge's -c skills.config:
// every user-scope skill an agent was not assigned, under each CODEX_HOME in
// homes and under the user's own ~/.agents/skills (a User-scope root codex
// scans as well, where nothing is ever assigned). list decides how far each
// root is searched. A home dir that cannot be resolved is an inventory that
// cannot be read, so it fails like any other (Sonnet review, 3a-2).
func codexUnassignedSkills(homes, allowedNames []string, userHomeDir func() (string, error), list func(string, map[string]bool) ([]string, error)) ([]string, error) {
	allowed := toSet(allowedNames)
	var paths []string
	for _, home := range homes {
		found, err := list(filepath.Join(home, "skills"), allowed)
		if err != nil {
			return nil, err
		}
		paths = append(paths, found...)
	}
	home, err := userHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve user home for ~/.agents/skills: %w", err)
	}
	personal, err := list(filepath.Join(home, ".agents", "skills"), nil)
	if err != nil {
		return nil, err
	}
	return append(paths, personal...), nil
}

// unassignedSkillDirs lists the absolute SKILL.md paths of the skill
// directories under root whose name is not in allowed, sorted for a stable
// profile. Hidden entries (codex's own .system bundle cache), plain files
// and directories without a SKILL.md are skipped. A missing root is simply
// empty; any other read failure is an error - an unreadable inventory
// cannot be an empty one, or a transient EACCES would leave every
// personal skill enabled.
func unassignedSkillDirs(root string, allowed map[string]bool) ([]string, error) {
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read skills dir %s: %w", root, err)
	}
	var paths []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || allowed[e.Name()] {
			continue
		}
		skillFile := filepath.Join(root, e.Name(), "SKILL.md")
		if _, err := os.Stat(skillFile); err != nil {
			continue
		}
		paths = append(paths, skillFile)
	}
	sort.Strings(paths)
	return paths, nil
}

// tomlString renders v as a TOML basic string. Go's %q is only a valid TOML
// basic string when nothing needs an escape TOML lacks (\x.., \a, \v for
// control characters), so control characters are refused outright - none
// of a server name, plugin id or skill path should ever carry one, and a
// profile line that codex would fail to parse is a profile that disables
// nothing.
func tomlString(v string) (string, error) {
	// Invalid UTF-8 ranges as U+FFFD (which passes the control check) but
	// %q renders the raw byte as \x.. - on Linux a directory name is any
	// byte string, so this is reachable through unassignedSkillDirs
	// (Sonnet review, 3a-2).
	if !utf8.ValidString(v) {
		return "", fmt.Errorf("value %q is not valid UTF-8", v)
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("value %q contains a control character", v)
		}
	}
	return fmt.Sprintf("%q", v), nil
}

func toSet(items []string) map[string]bool {
	set := make(map[string]bool, len(items))
	for _, it := range items {
		set[it] = true
	}
	return set
}

// CodexMCPServerConfig is the common Codex stdio server shape used by both
// profile provisioning and invocation-local bridge overrides.
type CodexMCPServerConfig struct {
	ID               string
	Command          string
	Args             []string
	Env              map[string]string
	AutoApproveTools []string
}

// AssignedCodexMCPSkills resolves an agent's current type=mcp assignments,
// applies its vault read scopes, and omits any caller-selected MCP skips.
// Profile provisioning and the approval bridge use the same assignment set.
func AssignedCodexMCPSkills(skillIDs []string, table *Table, scopes []string, skip map[string]bool) []Skill {
	if table == nil {
		return nil
	}
	var assigned []Skill
	for _, id := range skillIDs {
		if skip[id] {
			continue
		}
		skill, ok := table.Resolve(id)
		if !ok || skill.Type != "mcp" {
			continue
		}
		assigned = append(assigned, WithVaultAllowedDirs(skill, scopes))
	}
	return assigned
}

func codexMCPServerFromSkill(s Skill) (CodexMCPServerConfig, bool) {
	if s.Type != "mcp" {
		return CodexMCPServerConfig{}, false
	}
	transport, _ := s.Connection["transport"].(string)
	if transport != "stdio" {
		return CodexMCPServerConfig{}, false
	}
	command, _ := s.Connection["command"].(string)
	if command == "" {
		return CodexMCPServerConfig{}, false
	}

	server := CodexMCPServerConfig{
		ID:               s.ID,
		Command:          command,
		AutoApproveTools: s.MCPPolicy.AutoApprovedTools(transport),
	}
	switch args := s.Connection["args"].(type) {
	case []any:
		for _, arg := range args {
			server.Args = append(server.Args, fmt.Sprint(arg))
		}
	case []string:
		server.Args = append(server.Args, args...)
	}
	server.Env = codexMCPEnvironment(s.Connection["env"])
	return server, true
}

func codexMCPEnvironment(value any) map[string]string {
	env := map[string]string{}
	switch values := value.(type) {
	case map[string]any:
		for name, value := range values {
			env[name] = fmt.Sprint(value)
		}
	case map[string]string:
		for name, value := range values {
			env[name] = value
		}
	}
	return env
}

// CodexMCPServerConfigs interprets assigned skills with the same
// Skill-to-server logic as profile provisioning.
func CodexMCPServerConfigs(mcpSkills []Skill) []CodexMCPServerConfig {
	var servers []CodexMCPServerConfig
	for _, skill := range mcpSkills {
		server, ok := codexMCPServerFromSkill(skill)
		if ok {
			servers = append(servers, server)
		}
	}
	return servers
}

// CodexMCPServerConfigArgs encodes one server command and argument list as
// invocation-local Codex config overrides.
func CodexMCPServerConfigArgs(id, command string, serverArgs []string, autoApproveTools ...string) ([]string, error) {
	if !codexMCPConfigKeyPattern.MatchString(id) {
		return nil, fmt.Errorf("skills: Codex MCP server id %q is not a supported config key", id)
	}
	key := "mcp_servers." + id
	encodedCommand, err := tomlString(command)
	if err != nil {
		return nil, fmt.Errorf("skills: invalid Codex MCP command: %w", err)
	}
	args := []string{"-c", key + ".command=" + encodedCommand}
	encodedArgs := make([]string, 0, len(serverArgs))
	for _, value := range serverArgs {
		encoded, err := tomlString(value)
		if err != nil {
			return nil, fmt.Errorf("skills: invalid Codex MCP argument: %w", err)
		}
		encodedArgs = append(encodedArgs, encoded)
	}
	args = append(args, "-c", key+".args=["+strings.Join(encodedArgs, ", ")+"]")
	for _, tool := range autoApproveTools {
		encodedTool, err := codexMCPConfigKeySegment(tool)
		if err != nil {
			return nil, fmt.Errorf("skills: invalid Codex MCP tool name: %w", err)
		}
		args = append(args, "-c", key+".tools."+encodedTool+`.approval_mode="`+codexMCPApprovedToolMode+`"`)
	}
	return args, nil
}

const codexMCPApprovedToolMode = "approve"

func codexMCPConfigKeySegment(value string) (string, error) {
	if codexMCPConfigKeyPattern.MatchString(value) {
		return value, nil
	}
	return tomlString(value)
}

func renderMCPServerBlock(s Skill) ([]byte, bool, error) {
	server, ok := codexMCPServerFromSkill(s)
	if !ok {
		return nil, false, nil
	}

	var b []byte
	b = fmt.Appendf(b, "[mcp_servers.%s]\n", server.ID)
	b = fmt.Appendf(b, "command = %q\n", server.Command)

	b = append(b, "args = ["...)
	for i, arg := range server.Args {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = fmt.Appendf(b, "%q", arg)
	}
	b = append(b, "]\n"...)

	if len(server.Env) > 0 {
		keys := make([]string, 0, len(server.Env))
		for k := range server.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys) // deterministic output - map iteration order isn't
		b = fmt.Appendf(b, "\n[mcp_servers.%s.env]\n", server.ID)
		for _, k := range keys {
			b = fmt.Appendf(b, "%s = %q\n", k, server.Env[k])
		}
	}
	for _, tool := range server.AutoApproveTools {
		encodedTool, err := codexMCPConfigKeySegment(tool)
		if err != nil {
			return nil, false, err
		}
		b = fmt.Appendf(b, "\n[mcp_servers.%s.tools.%s]\napproval_mode = %q\n", server.ID, encodedTool, codexMCPApprovedToolMode)
	}
	b = append(b, '\n')
	return b, true, nil
}
