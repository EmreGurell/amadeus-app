package skills

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"amadeus/internal/envfilter"
)

// CodexPluginTimeout bounds each codex plugin subcommand - matches
// materialize.go's CloneTimeout (a marketplace add can itself clone a repo
// under the hood).
const CodexPluginTimeout = 60 * time.Second

// marketplaceAddResult is `codex plugin marketplace add ... --json`'s
// response shape - verified live 2026-08-23 (real codex v0.147.0):
// {"marketplaceName":"...", "installedRoot":"...", "alreadyAdded":bool}.
type marketplaceAddResult struct {
	MarketplaceName string `json:"marketplaceName"`
}

// pluginListResult is `codex plugin list --json`'s response shape -
// verified live: {"installed":[...], "available":[...]}, both arrays of
// entries carrying "pluginId" already as the full "<name>@<marketplace>"
// string codex plugin add/remove expect.
type pluginListResult struct {
	Installed []pluginEntry `json:"installed"`
	Available []pluginEntry `json:"available"`
}

type pluginEntry struct {
	PluginID string `json:"pluginId"`
}

// InstallCodexPlugin implements the Amadeus#13 spec's "Codex plugin akışı"
// for one type=prompt skill on one codex account, scoped to that account's
// isolated CODEX_HOME (configEnv/configPath - the same env-var injection
// cliexec.Run uses, e.g. CODEX_HOME=/.../codex-1) - never the user's own
// ~/.codex.
//
// IMPORTANT, corrects an earlier assumption in the filed spec: Amadeus
// cannot choose the marketplace name. `codex plugin marketplace add`
// derives it from the target repo's own manifest
// (.agents/plugins/marketplace.json's "name" field) - verified live
// 2026-08-23 against a real local test marketplace, a repo whose manifest
// said "amadeus-test" registered as "amadeus-test" regardless of the
// source path/URL used to add it. So this function reads the resolved name
// back from the add response instead of predicting "skill-<id>".
//
// Returns the resolved pluginId ("<name>@<marketplace>", exactly as codex
// plugin add/remove expect it) - dashboard-backend's
// account_skill_installs.plugin_id persists this unchanged for later
// removal; no separate marketplace identifier needs tracking since it's
// always recoverable from the "@" suffix (marketplaceFromPluginID).
func InstallCodexPlugin(ctx context.Context, configEnv, configPath string, skill Skill) (pluginID string, err error) {
	ctx, cancel := context.WithTimeout(ctx, CodexPluginTimeout)
	defer cancel()
	env := codexEnv(configEnv, configPath)

	addArgs := []string{"plugin", "marketplace", "add", skill.RepoURL, "--json"}
	if skill.Ref != "" {
		addArgs = append(addArgs, "--ref", skill.Ref)
	}
	addOut, err := runCodex(ctx, env, addArgs...)
	if err != nil {
		return "", fmt.Errorf("skills: codex plugin marketplace add %s: %w", skill.RepoURL, err)
	}
	var addResult marketplaceAddResult
	if err := json.Unmarshal(addOut, &addResult); err != nil || addResult.MarketplaceName == "" {
		return "", fmt.Errorf(
			"skills: codex plugin marketplace add %s: unrecognized response %s",
			skill.RepoURL, string(addOut),
		)
	}
	marketplace := addResult.MarketplaceName

	// --available includes plugins the marketplace publishes but that
	// aren't installed yet - right after a fresh marketplace add, nothing
	// is installed, so omitting --available would always see 0 plugins.
	listOut, err := runCodex(ctx, env, "plugin", "list", "--marketplace", marketplace, "--available", "--json")
	if err != nil {
		_, _ = runCodex(ctx, env, "plugin", "marketplace", "remove", marketplace, "--json")
		return "", fmt.Errorf("skills: codex plugin list --marketplace %s: %w", marketplace, err)
	}
	ids, err := parsePluginIDs(listOut)
	if err != nil {
		_, _ = runCodex(ctx, env, "plugin", "marketplace", "remove", marketplace, "--json")
		return "", fmt.Errorf("skills: parse plugin list for %s: %w", marketplace, err)
	}
	if len(ids) != 1 {
		_, _ = runCodex(ctx, env, "plugin", "marketplace", "remove", marketplace, "--json")
		return "", fmt.Errorf(
			"skills: repo %s published %d plugin(s) via marketplace %s, want exactly 1 (single-plugin repos only, per spec)",
			skill.RepoURL, len(ids), marketplace,
		)
	}
	pluginID = ids[0]

	if _, err := runCodex(ctx, env, "plugin", "add", pluginID, "--json"); err != nil {
		_, _ = runCodex(ctx, env, "plugin", "marketplace", "remove", marketplace, "--json")
		return "", fmt.Errorf("skills: codex plugin add %s: %w", pluginID, err)
	}

	return pluginID, nil
}

// ProvisionCodexAuthoredSkill installs a locally-authored Agent Skill into
// one account's isolated CODEX_HOME. Authored skills have no marketplace
// repository, so routing them through InstallCodexPlugin can only fail with
// an empty repo URL. The canonical document has already been materialized by
// Materialize; this copy keeps Codex discovery account-scoped.
//
// Returns the skill directory name (the frontmatter name) so the caller can
// list it as assigned in WriteCodexProfile's CodexAllowed.SkillNames.
func ProvisionCodexAuthoredSkill(configPath, materializedBaseDir string, skill Skill) (string, error) {
	document, skillName, err := canonicalSkillDocument(skill)
	if err != nil {
		return "", fmt.Errorf("skills: provision authored Codex skill %s: %w", skill.ID, err)
	}

	// Read the materialized copy rather than trusting in-memory content only;
	// this verifies the exact artifact Claude and Codex are meant to share.
	materializedPath := filepath.Join(MaterializedDir(materializedBaseDir, skill.ID), "SKILL.md")
	materialized, err := os.ReadFile(materializedPath)
	if err != nil {
		return "", fmt.Errorf("skills: read materialized Codex skill %s: %w", skill.ID, err)
	}
	if string(materialized) != string(document) {
		return "", fmt.Errorf("skills: materialized Codex skill %s is stale", skill.ID)
	}

	dir := filepath.Join(configPath, "skills", skillName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("skills: mkdir Codex skill %s: %w", skill.ID, err)
	}
	path := filepath.Join(dir, "SKILL.md")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, materialized, 0o644); err != nil {
		return "", fmt.Errorf("skills: write Codex skill tmp %s: %w", skill.ID, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", fmt.Errorf("skills: install Codex skill %s: %w", skill.ID, err)
	}
	return skillName, nil
}

// RemoveCodexPlugin reverses InstallCodexPlugin: uninstalls pluginID (the
// exact "<name>@<marketplace>" string Install returned/the caller
// persisted) then removes its marketplace, scoped to the same account. Both
// steps always run, even if the first fails - a partial prior failure
// (plugin removed, marketplace remove never ran) still gets fully cleaned
// up on retry. Errors from both steps are joined, not swallowed.
func RemoveCodexPlugin(ctx context.Context, configEnv, configPath, pluginID string) error {
	ctx, cancel := context.WithTimeout(ctx, CodexPluginTimeout)
	defer cancel()
	env := codexEnv(configEnv, configPath)

	marketplace := marketplaceFromPluginID(pluginID)
	if marketplace == "" {
		return fmt.Errorf("skills: RemoveCodexPlugin: pluginID %q has no @marketplace suffix", pluginID)
	}

	var errs []error
	if _, err := runCodex(ctx, env, "plugin", "remove", pluginID, "--json"); err != nil {
		errs = append(errs, fmt.Errorf("plugin remove: %w", err))
	}
	if _, err := runCodex(ctx, env, "plugin", "marketplace", "remove", marketplace, "--json"); err != nil {
		errs = append(errs, fmt.Errorf("marketplace remove: %w", err))
	}
	if len(errs) > 0 {
		return fmt.Errorf("skills: RemoveCodexPlugin %s: %w", pluginID, errors.Join(errs...))
	}
	return nil
}

func marketplaceFromPluginID(pluginID string) string {
	_, marketplace, ok := strings.Cut(pluginID, "@")
	if !ok {
		return ""
	}
	return marketplace
}

func codexEnv(configEnv, configPath string) []string {
	return append(envfilter.HelperEnviron(), fmt.Sprintf("%s=%s", configEnv, configPath))
}

func runCodex(ctx context.Context, env []string, args ...string) ([]byte, error) {
	cmd := envfilter.CommandContext(ctx, "codex", args...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("codex %v: %w (%s)", args, err, string(out))
	}
	return out, nil
}

// parsePluginIDs collects unique plugin ids from a `codex plugin list
// --available --json` response, combining "installed" and "available" so a
// plugin that happens to already be installed (e.g. a re-run after a
// partial failure) is still counted.
func parsePluginIDs(raw []byte) ([]string, error) {
	var result pluginListResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("unrecognized codex plugin list --json shape: %w (%s)", err, string(raw))
	}
	seen := make(map[string]bool)
	var ids []string
	for _, entries := range [][]pluginEntry{result.Installed, result.Available} {
		for _, e := range entries {
			if e.PluginID != "" && !seen[e.PluginID] {
				seen[e.PluginID] = true
				ids = append(ids, e.PluginID)
			}
		}
	}
	return ids, nil
}
