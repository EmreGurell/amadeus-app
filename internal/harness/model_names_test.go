package harness

import (
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/namescan"
)

// What a model can do is decided in modelcaps, never by a condition on a
// model or brand name in the loop, its tools or the engine (H3.1a). This
// reads the source for the ways such a condition (or a second table) is
// written (namescan.Decisions):
//
//   - a string literal that is or starts like a model, brand or adapter name;
//   - a strings/regexp/slices call, a comparison or a switch on something
//     called model, brand or adapter;
//   - an adapter name constant (AdapterName, OllamaAdapter) anywhere.
//
// The native path outside the harness has the same test in its own packages
// (httpapi, accounts, modelcatalog; H3.1d).
//
// Not read: modelcaps itself (the table) and the adapters' own wire code,
// where only the calls on a model name are checked (the window tables that
// used to be there).
func TestNoCapabilityDecisionOnModelNames(t *testing.T) {
	// Per file and enclosing function ("" outside one), the findings that are
	// not capability decisions, and why.
	const (
		room      = "brand participants of a room (CLI identities)"
		brandChat = "a chat with a local server's model itself: its reserved agent id, on an account of that brand (H3.6o)"
		respond   = "room responder selection, its own work"
		explore   = "Explore's fixed model table (H6.3a)"
		drivers   = "names of the CLI drivers"
		adapters  = "the brand to adapter table and the list of adapters"
		// H3.2a: facts about an adapter's credential and endpoint, kept with
		// the adapters' table rather than spread over the engine.
		credential = "which adapter reads a subscription's token (openAICredential)"
		endpoint   = "the adapter's built-in endpoint is this machine"
		numCtx     = "the server loads a model with the num_ctx each request carries, not the window its model info names (N32, K1)"
	)
	allowed := map[string]map[string]string{
		"engine/engine.go": {
			`buildGate: literal "brand:"`:                "no agent record to read a policy from",
			`roomParticipantBrand: literal "brand:"`:     room,
			`resolveBrandAccount: compare account.Brand`: room,
			`: literal "brand:"`:                         brandChat,
			`resolveAccount: compare account.Brand`:      brandChat,
		},
		// H6.3a: Explore's model choice is a fixed rule table of the product, not
		// a statement of what a model can do; Codex and remote accounts are left
		// out of it on purpose.
		// The engine's resolver decides nothing on a brand any more: it asks
		// tools.ExploreEligibility, the same test the candidate list uses.
		"tools/explore_models.go": {
			`: literal "claude-haiku-5-5"`:                        explore,
			`: literal "claude-sonnet-5-5"`:                       explore,
			`: literal "claude"`:                                  explore,
			`ExploreEligibility: compare a.Brand`:                 explore,
			`ExploreEligibility: literal "codex"`:                 explore,
			`ExploreEligibility: literal "claude"`:                explore,
			`ExploreEligibility: call strings.TrimSpace(a.Model)`: explore,
			`ExploreCandidates: call strings.TrimSpace(a.Model)`:  explore,
		},
		"engine/summarizer.go": {
			`compactionSummarizer: compare setting.Model`: "the setting names the session's own account and model: one summary path, not a capability",
		},
		"memory/layers.go":    {`AgentScope: literal "brand:"`: "an agent-less brand chat has no agent layer of its own (H4.1a)"},
		"room/room.go":        {`SessionIDFor: literal "brand:"`: room},
		"tools/recall.go":     {`RecallOwner: literal "brand:"`: "an agent-less brand chat owns no history of its own"},
		"tools/cron_write.go": {`Execute: literal "brand:"`: "an agent-less brand chat has no agent a scheduled prompt could run as (H7.2b)"},
		"tools/room.go": {
			`resolveRoomParticipantID: literal "brand:"`: room,
			`roomParticipantBrand: literal "brand:"`:     room,
		},
		"tools/room_responder_select.go": {
			`localOllamaTarget: literal "ollama"`:                      respond,
			`localOllamaTarget: call strings.EqualFold(account.Brand)`: respond,
		},
		"instructions/instructions.go": {`section: literal "CLAUDE.md"`: "a file name"},
		// H5.1e: directory names in the protected path table; a write there
		// asks, whatever model runs.
		"tools/protected_paths.go": {
			`: literal ".claude"`: "a directory name",
			`: literal ".codex"`:  "a directory name",
			`: literal ".gemini"`: "a directory name",
		},
		"sandbox/profile.go": {
			`: literal ".claude"`: "a directory name the sandbox hides (H5.2b)",
			`: literal ".codex"`:  "a directory name the sandbox hides (H5.2b)",
			`: literal ".gemini"`: "a directory name the sandbox hides (H5.2b)",
		},
		"driver/cli.go": {
			`NewClaudeCode: literal "claude"`:       drivers,
			`NewCodex: literal "codex"`:             drivers,
			`NewAntigravity: literal "antigravity"`: drivers,
		},
		"driver/driver.go": {
			`: literal "claude-code"`: drivers,
			`: literal "codex"`:       drivers,
			`: literal "antigravity"`: drivers,
		},
		"provider/registry/registry.go": {
			`: adapter constant`:                                adapters,
			`: literal "ollama"`:                                adapters,
			`: literal "codex"`:                                 adapters,
			`: literal "openai"`:                                adapters,
			`: literal "claude"`:                                adapters,
			`: literal "anthropic"`:                             adapters,
			`AdapterForBrand: index by brand`:                   adapters,
			`AdapterForBrand: call strings.ToLower(brand)`:      adapters,
			`DrivesNatively: adapter constant`:                  credential,
			`DrivesNatively: compare openai.AdapterName`:        credential,
			`DefaultsToThisMachine: adapter constant`:           endpoint,
			`DefaultsToThisMachine: compare ollama.AdapterName`: endpoint,
			`LoadedWindow: adapter constant`:                    numCtx,
			`LoadedWindow: compare ollama.AdapterName`:          numCtx,
		},
	}

	found := namescan.Found{}
	err := filepath.WalkDir(".", func(path string, e fs.DirEntry, err error) error {
		// Another package's test keeps its own folder here while it runs, and
		// takes it away under the walk (approval's .risky-test-*).
		if strings.Contains(filepath.ToSlash(path), "/.") {
			if e != nil && e.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err != nil {
			return err
		}
		path = filepath.ToSlash(path)
		if e.IsDir() {
			if path == "modelcaps" || e.Name() == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		adapter := strings.HasPrefix(path, "provider/") && !strings.HasPrefix(path, "provider/registry/")
		findings, err := namescan.File(path, adapter)
		if err != nil {
			return err
		}
		found.Add(path, findings)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) == 0 {
		t.Fatal("nothing read")
	}
	// An exception nothing needs any more would hide the next one: Check
	// fails on that too.
	namescan.Check(t, found, allowed, "modelcaps")
}
