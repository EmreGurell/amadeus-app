package skills

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"amadeus/internal/envfilter"
)

// CloneTimeout matches the dashboard-backend's SkillImportService clone
// timeout (Amadeus#13 adım 2) - same ceiling, applied here too since
// materialize can re-clone at gateway startup/sync, not just at import time.
const CloneTimeout = 60 * time.Second

// MaterializeAll re-materializes every skill in t under baseDir - a real gap
// found dogfooding (2026-08-23): Bootstrap only loads the Table into memory,
// it never writes anything to disk, so a gateway restart silently left every
// previously-working --plugin-dir/--mcp-config pointing at nothing until
// each skill happened to receive a fresh create/update push. Called once at
// startup, right after Bootstrap, in main.go. One skill's failure is logged
// via logf and does not stop the rest - a broken skill (e.g. a repo that
// stopped existing) shouldn't make every OTHER skill unusable too.
func MaterializeAll(ctx context.Context, t *Table, baseDir string, logf func(format string, args ...any)) {
	started := time.Now()
	list := t.List()
	removeStaleStaging(baseDir, list)
	for _, s := range list {
		skillStarted := time.Now()
		if _, err := Materialize(ctx, s, baseDir); err != nil {
			logf("skills: materialize %s at startup failed: %v", s.ID, err)
		} else if took := time.Since(skillStarted); took > 2*time.Second {
			logf("skills: materialize %s took %s", s.ID, took.Round(time.Millisecond))
		}
	}
	logf("skills: %d skills materialized in %s", len(list), time.Since(started).Round(time.Millisecond))
}

// MaterializedDir returns the directory Materialize writes/wrote skillID
// into under baseDir - the exact path a type=prompt skill's --plugin-dir
// should point at (router.resolveBrandAndArgs uses this, not its own
// filepath.Join, so the directory convention lives in one place).
func MaterializedDir(baseDir, skillID string) string {
	return filepath.Join(baseDir, skillID)
}

// MaterializedMCPConfigPath returns the mcp-config.json path Materialize
// writes for a type=mcp skill - the exact path a claude-brand agent's
// --mcp-config should point at for this skill.
func MaterializedMCPConfigPath(baseDir, skillID string) string {
	return filepath.Join(MaterializedDir(baseDir, skillID), "mcp-config.json")
}

// IsVaultScoped reports whether skill opts into per-agent vault scope
// injection. The tag is meaningful only for MCP servers.
func IsVaultScoped(skill Skill) bool {
	if skill.Type != "mcp" {
		return false
	}
	for _, tag := range skill.Tags {
		if tag == "vault-scoped" {
			return true
		}
	}
	return false
}

// WithVaultAllowedDirs returns a copy of a vault-scoped MCP skill whose
// server env carries the agent's allowed top-level vault directories.
func WithVaultAllowedDirs(skill Skill, scopes []string) Skill {
	if !IsVaultScoped(skill) {
		return skill
	}

	connection := make(map[string]any, len(skill.Connection)+1)
	for key, value := range skill.Connection {
		connection[key] = value
	}
	env := make(map[string]any)
	switch current := skill.Connection["env"].(type) {
	case map[string]any:
		for key, value := range current {
			env[key] = value
		}
	case map[string]string:
		for key, value := range current {
			env[key] = value
		}
	}
	env["OBSIDIAN_ALLOWED_DIRS"] = strings.Join(scopes, ",")
	connection["env"] = env
	skill.Connection = connection
	return skill
}

// WriteAgentMCPConfig writes a vault-scoped MCP config for one agent and
// scope set. Scope-specific filenames prevent concurrent turns with changed
// policies from reusing each other's server environment.
func WriteAgentMCPConfig(skill Skill, baseDir, agentID string, scopes []string) (string, error) {
	if !IsVaultScoped(skill) {
		return "", fmt.Errorf("skills: %s is not a vault-scoped MCP skill", skill.ID)
	}

	materialized := WithVaultAllowedDirs(skill, scopes)
	config := map[string]any{
		"mcpServers": map[string]any{
			skill.ID: RuntimeConnection(materialized.Connection),
		},
	}
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return "", fmt.Errorf("skills: encode agent MCP config for %s: %w", skill.ID, err)
	}
	data = append(data, '\n')

	dir := MaterializedDir(baseDir, skill.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("skills: mkdir agent MCP config directory: %w", err)
	}
	path := MaterializedAgentMCPConfigPath(baseDir, skill.ID, agentID, scopes)
	tmpFile, err := os.CreateTemp(dir, ".mcp-config-*.tmp")
	if err != nil {
		return "", fmt.Errorf("skills: create agent MCP config: %w", err)
	}
	tmpPath := tmpFile.Name()
	removeTmp := true
	defer func() {
		if removeTmp {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return "", fmt.Errorf("skills: secure agent MCP config: %w", err)
	}
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return "", fmt.Errorf("skills: write agent MCP config: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return "", fmt.Errorf("skills: close agent MCP config: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return "", fmt.Errorf("skills: install agent MCP config: %w", err)
	}
	removeTmp = false
	return path, nil
}

// MaterializedAgentMCPConfigPath returns the per-agent config path for a
// vault-scoped MCP skill and scope set.
func MaterializedAgentMCPConfigPath(baseDir, skillID, agentID string, scopes []string) string {
	digest := sha256.Sum256([]byte(strings.Join(scopes, ",")))
	name := fmt.Sprintf("mcp-config.%s.%x.json", CodexProfileName(agentID), digest)
	return filepath.Join(MaterializedDir(baseDir, skillID), name)
}

// Materialize writes skill's real content to disk under baseDir/<id>/, so
// a later step's --plugin-dir/--mcp-config wiring has a real path to point
// at. Returns the materialized directory. Idempotent: re-materializing an
// already-materialized skill wipes and rebuilds the directory, so an
// updated skill (new content, new ref) never leaves stale files behind.
func Materialize(ctx context.Context, skill Skill, baseDir string) (string, error) {
	dir := MaterializedDir(baseDir, skill.ID)
	if isGitClone(skill) {
		return materializeClone(ctx, skill, dir)
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", fmt.Errorf("skills: clean %s: %w", dir, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("skills: mkdir %s: %w", dir, err)
	}

	switch skill.Type {
	case "prompt":
		if err := materializePrompt(ctx, skill, dir); err != nil {
			return "", err
		}
	case "mcp":
		if err := materializeMCP(skill, dir); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("skills: materialize %s: unknown type %q", skill.ID, skill.Type)
	}
	return dir, nil
}

// cloneMarker records which repo+commit a materialized clone holds. It is
// written last, after the clone succeeded, so its presence means "complete".
const cloneMarker = ".amadeus-clone"

// isPinnedClone reports a skill whose whole repo is cloned at a fixed commit.
// Only these are expensive: hyperframes is a 1.4 GB repo, and re-downloading
// it at every gateway start cost 30+ seconds (60 when the network was slow,
// at which point the clone was killed and the skill was left empty).
func isGitClone(skill Skill) bool {
	return skill.Type == "prompt" && skill.Source == "github" && skill.Content == "" && skill.RepoURL != ""
}

// isPinnedClone reports a clone whose ref is a full commit id, the only kind
// that may be kept between starts.
func isPinnedClone(skill Skill) bool {
	return isGitClone(skill) && commitSHAPattern.MatchString(skill.Ref)
}

// commitSHAPattern admits only a full commit id. A branch or tag can move, so
// it is refreshed on every start instead of being frozen by the marker.
var commitSHAPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// stagingPrefix names the scratch directories a rebuild clones into, beside the
// skill directories under the same base. Unique per attempt, so one skill's
// rebuild can never touch another skill's directory.
const stagingPrefix = ".materializing-"

func cloneFingerprint(skill Skill) string {
	sum := sha256.Sum256([]byte(skill.RepoURL + "\x00" + skill.Ref))
	return fmt.Sprintf("%x", sum)
}

// materializeClone keeps an existing clone that is already at the skill's repo
// and commit (full SHAs only), and otherwise rebuilds it beside the old copy.
// A branch, tag or empty ref is always refreshed, but through the same staging
// directory, so a failed refresh keeps the previous working copy as well.
// A commit is immutable, so a matching marker means nothing could have changed
// upstream. The new clone replaces the old one only after it succeeded: a
// failed or timed-out download no longer destroys a working copy.
func materializeClone(ctx context.Context, skill Skill, dir string) (string, error) {
	fingerprint := cloneFingerprint(skill)
	if isPinnedClone(skill) {
		if marker, err := os.ReadFile(filepath.Join(dir, cloneMarker)); err == nil && strings.TrimSpace(string(marker)) == fingerprint {
			if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
				return dir, nil
			}
		}
		// A clone from before the marker existed is adopted when its HEAD already is
		// the pinned commit, instead of downloading the same bytes again.
		if cloneIsAtRef(ctx, dir, skill.Ref) {
			if err := os.WriteFile(filepath.Join(dir, cloneMarker), []byte(fingerprint+"\n"), 0o644); err == nil {
				return dir, nil
			}
		}
	}

	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", fmt.Errorf("skills: mkdir %s: %w", filepath.Dir(dir), err)
	}
	staging, err := os.MkdirTemp(filepath.Dir(dir), stagingPrefix)
	if err != nil {
		return "", fmt.Errorf("skills: staging for %s: %w", skill.ID, err)
	}
	if err := cloneAtRef(ctx, skill.RepoURL, skill.Ref, staging); err != nil {
		_ = os.RemoveAll(staging)
		return "", err
	}
	if err := os.WriteFile(filepath.Join(staging, cloneMarker), []byte(fingerprint+"\n"), 0o644); err != nil {
		_ = os.RemoveAll(staging)
		return "", fmt.Errorf("skills: write clone marker for %s: %w", skill.ID, err)
	}
	if err := os.RemoveAll(dir); err != nil {
		_ = os.RemoveAll(staging)
		return "", fmt.Errorf("skills: clean %s: %w", dir, err)
	}
	if err := os.Rename(staging, dir); err != nil {
		return "", fmt.Errorf("skills: install %s: %w", dir, err)
	}
	return dir, nil
}

// removeStaleStaging deletes scratch clones a killed gateway left behind. It
// runs once at startup, when no rebuild can be in flight.
func removeStaleStaging(baseDir string, registered []Skill) {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	owned := make(map[string]bool, len(registered))
	for _, skill := range registered {
		owned[skill.ID] = true
	}
	for _, entry := range entries {
		// A skill whose id happens to start with the prefix is a real skill, not scratch.
		if entry.IsDir() && strings.HasPrefix(entry.Name(), stagingPrefix) && !owned[entry.Name()] {
			_ = os.RemoveAll(filepath.Join(baseDir, entry.Name()))
		}
	}
}

func cloneIsAtRef(ctx context.Context, dir, ref string) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := envfilter.CommandContext(ctx, "git", "-C", dir, "rev-parse", "HEAD").Output()
	return err == nil && strings.TrimSpace(string(out)) == ref
}

// materializePrompt prefers skill.Content when it's set, regardless of
// source - a real gap found dogfooding (Amadeus#13, 2026-08-23): the
// dashboard-backend's detect() flow resolves ONE skill's text even from a
// github repo that bundles many (e.g. a monorepo with skills/<name>/
// SKILL.md nested many levels deep, not a bare root SKILL.md or a real
// .claude-plugin/ structure) - that resolved text is exactly what
// --plugin-dir needs to find at the materialized directory's ROOT. A full
// `git clone` of such a repo would put the actual skill file buried in a
// subdirectory --plugin-dir never looks in, silently making the skill
// unusable. Content is only ever set this way by the dashboard-backend
// (detect() or direct authoring) - it's never a signal to fabricate here.
//
// Only when Content is empty (source=github with no resolved single skill -
// a real .claude-plugin/ plugin structure with assets/commands beyond one
// file, or a codex-only plugin repo detect() correctly left blank) does
// this fall back to a full clone, since only the real repo tree can serve
// --plugin-dir in that case.
func materializePrompt(ctx context.Context, skill Skill, dir string) error {
	if skill.Content == "" && skill.Source == "github" {
		return cloneAtRef(ctx, skill.RepoURL, skill.Ref, dir)
	}
	document, skillName, err := canonicalSkillDocument(skill)
	if err != nil {
		return fmt.Errorf("skills: validate SKILL.md for %s: %w", skill.ID, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), document, 0o644); err != nil {
		return fmt.Errorf("skills: write SKILL.md for %s: %w", skill.ID, err)
	}
	if err := writeClaudePlugin(dir, skill, skillName, document); err != nil {
		return err
	}
	return nil
}

var skillNamePattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

func canonicalSkillDocument(skill Skill) ([]byte, string, error) {
	content := strings.TrimSpace(strings.ReplaceAll(skill.Content, "\r\n", "\n"))
	if strings.HasPrefix(content, "---\n") {
		end := strings.Index(content[4:], "\n---")
		if end < 0 {
			return nil, "", fmt.Errorf("frontmatter is not closed")
		}
		frontmatter := content[4 : 4+end]
		var name, description string
		for _, line := range strings.Split(frontmatter, "\n") {
			key, value, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			switch strings.TrimSpace(key) {
			case "name":
				name = strings.Trim(strings.TrimSpace(value), `"'`)
			case "description":
				description = strings.Trim(strings.TrimSpace(value), `"'`)
			}
		}
		if !skillNamePattern.MatchString(name) {
			return nil, "", fmt.Errorf("frontmatter name %q must be lower-case hyphen-case", name)
		}
		if description == "" {
			return nil, "", fmt.Errorf("frontmatter description is required")
		}
		return []byte(content + "\n"), name, nil
	}

	name := slugifySkillName(skill.Name)
	description := strings.TrimSpace(skill.Description)
	if description == "" {
		description = "Instructions for " + skill.Name + "."
	}
	quotedDescription, err := json.Marshal(description)
	if err != nil {
		return nil, "", fmt.Errorf("marshal description: %w", err)
	}
	document := fmt.Sprintf(
		"---\nname: %s\ndescription: %s\n---\n\n# %s\n\n%s\n",
		name, quotedDescription, skill.Name, content,
	)
	return []byte(document), name, nil
}

func slugifySkillName(name string) string {
	var out strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			out.WriteRune(r)
			lastDash = false
			continue
		}
		if out.Len() > 0 && !lastDash {
			out.WriteByte('-')
			lastDash = true
		}
	}
	result := strings.Trim(out.String(), "-")
	if result == "" {
		return "skill"
	}
	return result
}

func writeClaudePlugin(dir string, skill Skill, skillName string, document []byte) error {
	skillDir := filepath.Join(dir, "skills", skillName)
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		return fmt.Errorf("skills: mkdir Claude skill %s: %w", skill.ID, err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), document, 0o644); err != nil {
		return fmt.Errorf("skills: write Claude skill %s: %w", skill.ID, err)
	}

	manifestDir := filepath.Join(dir, ".claude-plugin")
	if err := os.MkdirAll(manifestDir, 0o755); err != nil {
		return fmt.Errorf("skills: mkdir Claude manifest %s: %w", skill.ID, err)
	}
	description := strings.TrimSpace(skill.Description)
	if description == "" {
		description = "Amadeus skill " + skill.Name
	}
	manifest, err := json.MarshalIndent(map[string]any{
		"name":        skillName,
		"version":     "0.1.0",
		"description": description,
		"skills":      "./skills/",
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("skills: marshal Claude manifest %s: %w", skill.ID, err)
	}
	manifest = append(manifest, '\n')
	if err := os.WriteFile(filepath.Join(manifestDir, "plugin.json"), manifest, 0o644); err != nil {
		return fmt.Errorf("skills: write Claude manifest %s: %w", skill.ID, err)
	}
	return nil
}

// materializeMCP writes a canonical mcp-config.json fragment (claude's
// --mcp-config shape: {"mcpServers": {"<id>": <connection>}}) - a later
// step's per-agent wiring reads this off disk when assembling that agent's
// combined --mcp-config/profile TOML, rather than re-touching this
// package's Table or the dashboard's secrets store directly.
func materializeMCP(skill Skill, dir string) error {
	payload := map[string]any{
		"mcpServers": map[string]any{skill.ID: RuntimeConnection(skill.Connection)},
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return fmt.Errorf("skills: marshal mcp config for %s: %w", skill.ID, err)
	}
	// Owner-only, file and directory: the connection carries resolved env
	// values and bearer tokens. The CLIs reading it run as this same user.
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("skills: secure mcp skill directory for %s: %w", skill.ID, err)
	}
	// A new 0600 file renamed over the old one: an existing 0644
	// mcp-config.json is never written into, it is replaced.
	path := filepath.Join(dir, "mcp-config.json")
	if err := writePrivateFile(path, ".mcp-config.json.*.tmp", data); err != nil {
		return fmt.Errorf("skills: write mcp-config.json for %s: %w", skill.ID, err)
	}
	return nil
}

// cloneAtRef clones repoURL and checks out ref. ref is expected to be a
// commit SHA (the dashboard-backend's SkillImportService.detect resolves
// HEAD to a SHA at import time, per the spec's "GitHub import kısıtları" -
// a pinned commit, not a floating branch) - `git clone --branch` only
// accepts refs the remote advertises (branches/tags), not arbitrary SHAs,
// so a pinned commit needs init+fetch+checkout instead of one clone call.
// An empty ref falls back to a plain shallow clone of the default branch.
func cloneAtRef(ctx context.Context, repoURL, ref, dir string) error {
	ctx, cancel := context.WithTimeout(ctx, CloneTimeout)
	defer cancel()

	if ref == "" {
		cmd := envfilter.CommandContext(ctx, "git", "clone", "--depth", "1", "--quiet", repoURL, dir)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("skills: git clone %s: %w (%s)", repoURL, err, string(out))
		}
		return nil
	}

	run := func(args ...string) error {
		cmd := envfilter.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("skills: git %v: %w (%s)", args, err, string(out))
		}
		return nil
	}

	if out, err := envfilter.CommandContext(ctx, "git", "init", "--quiet", dir).CombinedOutput(); err != nil {
		return fmt.Errorf("skills: git init %s: %w (%s)", dir, err, string(out))
	}
	if err := run("remote", "add", "origin", repoURL); err != nil {
		return err
	}
	if err := run("fetch", "--depth", "1", "--quiet", "origin", ref); err != nil {
		return err
	}
	if err := run("checkout", "--quiet", "FETCH_HEAD"); err != nil {
		return err
	}
	return nil
}

// Cleanup removes a skill's materialized directory. Unconditional - the
// caller (a later step: skill delete, or an agent's last assignment being
// removed) decides when it's safe to call.
func Cleanup(skillID, baseDir string) error {
	dir := filepath.Join(baseDir, skillID)
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("skills: cleanup %s: %w", dir, err)
	}
	return nil
}
