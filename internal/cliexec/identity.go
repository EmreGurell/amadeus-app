package cliexec

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"amadeus/internal/gwtemp"
	"amadeus/internal/harness/tools"
)

// prepareIdentity computes what one CLI invocation needs to carry an
// agent's identity/policy text (agents.RuntimeContext's output) into the
// model's context - the 2026-09-11 fix for EngineCLI/EngineBridge turns
// answering "who are you" as the raw claude/codex CLI instead of the
// configured Amadeus agent (EngineNative already had this via
// engine.systemPrompt; this is its CLI-side equivalent).
//
// Each brand gets its own real mechanism rather than one flag assumed to
// work everywhere:
//
//   - claude: --append-system-prompt, a real documented flag that layers on
//     top of Claude Code's own tool-use/safety instructions rather than
//     replacing them - returned as idArgs.
//   - codex: the developer_instructions config key adds instructions to the
//     current session. It is passed with -c as a TOML string, so Codex keeps
//     discovering repository AGENTS.md files normally and no user workDir is
//     modified. A fresh temp directory is still used for a plain chat turn
//     that has no workDir of its own; only that gateway-owned directory gets
//     --skip-git-repo-check because it is intentionally not a Git repository.
//   - ollama and any other/unrecognized brand: no system-prompt mechanism
//     of any kind for a one-shot `ollama run` invocation (confirmed against
//     `ollama run --help`) - identity is prepended to the prompt text
//     itself as a clearly delimited block. Crude compared to a real system
//     role, but every brand needs SOME fallback and this one needs no new
//     mechanism.
//
// An empty identity is a no-op except for bridged Codex turns: raw-brand
// participants still need the bridge instructions even without an agent.
func prepareIdentity(brand, identity, workDir string, cliArgs ...string) (idArgs []string, promptPrefix string, effectiveWorkDir string, cleanup func() error, err error) {
	noopCleanup := func() error { return nil }
	if brand == "codex" && hasAmadeusBridge(cliArgs) {
		if identity != "" {
			identity += "\n\n"
		}
		identity += codexBridgeSandboxNote
	}
	if identity == "" {
		return nil, "", workDir, noopCleanup, nil
	}

	switch brand {
	case "claude":
		return []string{"--append-system-prompt", identity}, "", workDir, noopCleanup, nil

	case "codex":
		// JSON string escaping is also valid TOML basic-string escaping and
		// preserves quotes and newlines in the configured identity.
		encodedIdentity, encodeErr := json.Marshal(identity)
		if encodeErr != nil {
			return nil, "", workDir, noopCleanup, fmt.Errorf("cliexec: encode Codex identity: %w", encodeErr)
		}
		idArgs = []string{"-c", "developer_instructions=" + string(encodedIdentity)}

		dir := workDir
		if dir == "" {
			parent, mkErr := gwtemp.Dir()
			if mkErr != nil {
				return nil, "", workDir, noopCleanup, fmt.Errorf("cliexec: identity temp dir: %w", mkErr)
			}
			tmp, mkErr := os.MkdirTemp(parent, "amadeus-codex-identity-*")
			if mkErr != nil {
				return nil, "", workDir, noopCleanup, fmt.Errorf("cliexec: identity temp dir: %w", mkErr)
			}
			dir = tmp
			cleanup = func() error { return os.RemoveAll(tmp) }
			idArgs = append(idArgs, "--skip-git-repo-check")
		} else {
			// Caller-owned workDirs must remain untouched by identity setup.
			cleanup = noopCleanup
		}
		return idArgs, "", dir, cleanup, nil

	default:
		return nil, identity + "\n\n---\n\n", workDir, noopCleanup, nil
	}
}

var codexBridgeSandboxNote = `Bu köprülü oturumda Codex'in kendi kabuk aracı kapalıdır; sandbox'ın read-only ve approval_policy=never görünmesi de beklenen, bilinçli bir durumdur; işin önünde engel değildir.
Dosya oluşturma/düzenleme ve komut çalıştırma Amadeus'un ` + tools.BridgeToolPrefix + tools.ToolWrite + `, ` + tools.BridgeToolPrefix + tools.ToolEdit + ` ve ` + tools.BridgeToolPrefix + tools.ToolBash + ` araçlarıyla yapılır.
Bu araçların kullanıcı onayını beklemesi normaldir, hata değildir.
"Sandbox read-only, dur" talimatında kendi sandbox bilgisine bakıp denemeden durmak yerine önce uygun Amadeus yazma aracını dene; yalnız araç hata verirse (erişim veya onay reddi gibi) gerçek hata metniyle bildir.`

// The executor receives the actual server-generated bridge config, rather than
// an agent engine label that cannot distinguish bridged and plain chat turns.
func hasAmadeusBridge(args []string) bool {
	const prefix = "mcp_servers.amadeus.url="
	for i := 0; i+1 < len(args); i++ {
		if args[i] != "-c" || !strings.HasPrefix(args[i+1], prefix) {
			continue
		}
		url, err := strconv.Unquote(strings.TrimPrefix(args[i+1], prefix))
		if err == nil && url != "" {
			return true
		}
	}
	return false
}
