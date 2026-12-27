package tools

import (
	"strings"

	"amadeus/internal/accounts"
)

// Which model serves an Explore search (H6.3a). This is the whole rule, kept in
// one short table on purpose: there is no classifier model call, and the main
// model never names a model or an account. A search of each depth walks its
// list in order and takes the first usable account; the next entry is tried
// only after a failure the gateway typed as the account's (ExploreFailure).
//
// Not here, deliberately:
//   - Codex accounts: the bridge cannot switch apply_patch off, so a Codex
//     worker could write.
//   - Claude API-key accounts and remote OpenAI compatible accounts: paid per
//     use at a price this table does not know.
//   - the main chat's own model: with nothing usable left the search fails and
//     says so; falling back to the expensive model would defeat the point.

// Explore depths, as the tool's depth parameter spells them.
const (
	ExploreQuick    = "quick"
	ExploreMedium   = "medium"
	ExploreThorough = "thorough"
)

// Models the table names.
const (
	exploreHaiku  = "claude-haiku-5-5"
	exploreSonnet = "claude-sonnet-5-5"
)

// exploreRule is one entry of a depth's list: a Claude account served with
// model, or (local) a local account served with its own model.
type exploreRule struct {
	model string
	local bool
}

// exploreModelRules is the table. Order is the order of preference.
var exploreModelRules = map[string][]exploreRule{
	ExploreQuick:    {{model: exploreHaiku}, {local: true}},
	ExploreMedium:   {{model: exploreHaiku}, {local: true}},
	ExploreThorough: {{model: exploreSonnet}, {model: exploreHaiku}, {local: true}},
}

// ExploreChoice is one account and model a search may run on.
type ExploreChoice struct {
	AccountID string
	Brand     string
	Model     string
	Local     bool
}

// exploreDepthOK reports whether depth is one of the three depths.
func exploreDepthOK(depth string) bool {
	_, ok := exploreModelRules[depth]
	return ok
}

// The two kinds of account a search may run on.
const (
	// ExploreKindClaude: a Claude subscription account served over the CLI
	// bridge (CanRunCLI). An API-key Claude account is not one.
	ExploreKindClaude = "claude"
	// ExploreKindLocal: a local account (Ollama or the like) with its own model,
	// served by the native engine.
	ExploreKindLocal = "local"
)

// ExploreEligibility is the one availability test, shared by the candidate list
// and by the engine's resolver, so a candidate always resolves. It says which
// kind of account a is for a search, "" when it is none: it must be active and
// able to run, and never a Codex account.
func ExploreEligibility(a accounts.Account) string {
	if !a.Active || a.Brand == "codex" {
		return ""
	}
	if a.Brand == "claude" {
		if a.CanRunCLI() {
			return ExploreKindClaude
		}
		return ""
	}
	if a.Local && strings.TrimSpace(a.Model) != "" && a.SupportsNativeEngine() {
		return ExploreKindLocal
	}
	return ""
}

// Bounds of the account text that reaches the answer.
const (
	exploreModelMax = 80
	exploreBrandMax = 40
)

// ExploreCandidates lists, in table order, the choices a search of depth may
// run on. Within one rule the accounts keep the account table's order. An
// account is usable when ExploreEligibility accepts it and it is not cooling
// down; an entry never appears twice. cooling may be nil.
func ExploreCandidates(depth string, table *accounts.Table, cooling func(accountID string) bool) []ExploreChoice {
	if table == nil {
		return nil
	}
	var out []ExploreChoice
	seen := map[string]bool{}
	add := func(a accounts.Account, model string) {
		key := a.ID + "\x00" + model
		if seen[key] {
			return
		}
		seen[key] = true
		// The model stays whole: it is what the worker is dispatched with. Only
		// the answer shows it clipped (exploreMarshal).
		out = append(out, ExploreChoice{AccountID: a.ID, Brand: a.Brand, Model: model, Local: a.Local})
	}
	for _, rule := range exploreModelRules[depth] {
		for _, a := range table.List() {
			if cooling != nil && cooling(a.ID) {
				continue
			}
			kind := ExploreEligibility(a)
			switch {
			case rule.local && kind == ExploreKindLocal:
				add(a, strings.TrimSpace(a.Model))
			case !rule.local && kind == ExploreKindClaude:
				add(a, rule.model)
			}
		}
	}
	return out
}
