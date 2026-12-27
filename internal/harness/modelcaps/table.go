package modelcaps

import (
	"regexp"
	"slices"
	"strings"
)

// The wire API names rows are scoped to: the adapters' own AdapterName values
// (the adapters import this package, so it cannot import them; the registry's
// test holds the two together).
const (
	AnthropicMessages = "anthropic-messages"
	OpenAIResponses   = "openai-responses"
	OllamaChat        = "ollama-chat"
	// OpenAIChat serves many providers; its rows are about the model a
	// (routed) name stands for.
	OpenAIChat = "openai-chat"
)

// readAs is how an adapter's ids are read before any row is matched; absent
// is as given. OpenAIChat's are often routed ("openai/gpt-5"): what follows
// the prefix is what the rows know (H3.1b). The other adapters' answers were
// fixed without it and stay.
var readAs = map[string]idForm{OpenAIChat: unrouted}

// claudeWindows: the adapters Claude's documented windows are an answer for.
// A gateway may allow less; its own model list, asked first, says so.
var claudeWindows = []string{AnthropicMessages, OpenAIChat}

// idForm is how a model id is read before it is matched. The three forms are
// the ones the separate tables used before they became this one; they are kept
// apart because unifying them would change answers.
type idForm int

const (
	// asWritten: the id exactly as configured.
	asWritten idForm = iota
	// folded: outer space and case ignored.
	folded
	// unrouted: folded, and only what follows the last "/" ("openai/gpt-4o").
	unrouted
)

func (f idForm) of(model string) string {
	if f == asWritten {
		return model
	}
	model = strings.ToLower(strings.TrimSpace(model))
	if f == unrouted {
		model = model[strings.LastIndex(model, "/")+1:]
	}
	return model
}

// pattern is one way to name models; exactly one of its fields is set (all
// empty matches every id).
type pattern struct {
	// prefix: a family by its start, as a whole name part (namePrefix).
	prefix string
	// family: the id itself, or the id and a "-" suffix (a snapshot date,
	// -codex, -pro).
	family string
	// dated: the id itself or a dated snapshot of it ("o3-2025-04-16").
	dated    string
	contains string
	re       *regexp.Regexp
}

func prefix(s string) pattern     { return pattern{prefix: s} }
func family(s string) pattern     { return pattern{family: s} }
func dated(s string) pattern      { return pattern{dated: s} }
func containing(s string) pattern { return pattern{contains: s} }
func anyModel() pattern           { return pattern{} }
func matching(re string) pattern  { return pattern{re: regexp.MustCompile(re)} }

func (p pattern) match(id string) bool {
	switch {
	case p.prefix != "":
		return namePrefix(id, p.prefix)
	case p.family != "":
		return id == p.family || strings.HasPrefix(id, p.family+"-")
	case p.dated != "":
		return id == p.dated || strings.HasPrefix(id, p.dated+"-20")
	case p.contains != "":
		return strings.Contains(id, p.contains)
	case p.re != nil:
		return p.re.MatchString(id)
	}
	return true
}

// nameSeparators end one part of a model id: "-" and "." (gpt-5-mini,
// gpt-5.5), ":" before an Ollama tag (gpt-5:latest) and "@" before a Vertex
// snapshot (claude-opus-4-6@20260115).
const nameSeparators = "-.:@"

// namePrefix reports whether id starts with p as a whole name part: id is p,
// p ends in a separator ("claude-"), or what follows p starts with one. So
// "gpt-5" names gpt-5-mini, gpt-5.3 and gpt-5:latest, not gpt-50 or gpt-5o
// (H3.1d, N61 #6). Every prefix row, of every field, reads it this way.
func namePrefix(id, p string) bool {
	rest, ok := strings.CutPrefix(id, p)
	switch {
	case !ok:
		return false
	case rest == "" || strings.ContainsRune(nameSeparators, rune(p[len(p)-1])):
		return true
	}
	return strings.ContainsRune(nameSeparators, rune(rest[0]))
}

// rule is one row: which models (form, pattern, exclude), on which adapters,
// and what is known about them.
type rule struct {
	form    idForm
	pattern pattern
	// exclude: an id containing one of these is not meant.
	exclude []string
	// only: the adapters the row is a fact about; nil is any, and a question
	// without an adapter never gets a scoped row.
	only []string
	// except: adapters the row says nothing about.
	except []string
	caps   Caps
}

func (r *rule) matches(q Query) bool {
	if r.only != nil && !slices.Contains(r.only, q.Adapter) {
		return false
	}
	if slices.Contains(r.except, q.Adapter) {
		return false
	}
	id := r.form.of(q.Model)
	for _, x := range r.exclude {
		if strings.Contains(id, x) {
			return false
		}
	}
	return r.pattern.match(id)
}

// window is a context window row. Scoped to adapters: the figures are what
// those adapters' backends take (OpenAI's is the subscription backend's bound,
// not the model's), and the same id behind another adapter is a proxy or a
// local tag with limits of its own. Case and outer space are ignored, as for
// image input and cost (H3.1d, N61 #5); a routing prefix is not removed here
// ("openai/gpt-5" is a proxy's name on these adapters, N61 #4).
func window(adapters []string, idPrefix string, tokens int) rule {
	return rule{form: folded, pattern: prefix(idPrefix), only: adapters, caps: Caps{ContextWindow: tokens}}
}

// onChat is a row about a model served over Chat Completions.
func onChat(p pattern, c Caps) rule {
	return rule{pattern: p, only: []string{OpenAIChat}, caps: c}
}

// seesImages is an image input row. Not for Ollama: a model name there is a
// local tag anyone may choose, and the server itself is asked instead.
func seesImages(p pattern) rule {
	return rule{form: folded, pattern: p, exclude: notImageVariants, except: []string{OllamaChat}, caps: Caps{ImageInput: Yes}}
}

// imageCost is an image cost row.
func imageCost(p pattern, c ImageCost) rule {
	return rule{form: unrouted, pattern: p, caps: Caps{ImageCost: c}}
}

func patch32(mulPct int) ImageCost { return ImageCost{Kind: ImageCostPatch32, MulPct: mulPct} }

func tiles(base, tile int) ImageCost { return ImageCost{Kind: ImageCostTiles, Base: base, Tile: tile} }

// notImageVariants are special-purpose variants inside the image families
// whose input is audio or search, not images (gpt-4o-audio-preview,
// gpt-4o-realtime-preview, gpt-4o-mini-transcribe, gpt-4o-mini-tts,
// gpt-4o-search-preview): none is in the vision guide's tables.
var notImageVariants = []string{"-audio", "-realtime", "-transcribe", "-tts", "-search"}

// table is every model fact Amadeus ships. For one field the first matching
// row wins, so a narrower row comes before a wider one it shares a start with
// (TestNoRowIsShadowed). Only documented facts go in; a field nobody stated
// for a model stays unknown. Field no row states today: PromptCache.
// MaxOutput is a model's limit; the Anthropic adapter's 16 000 is what it asks
// for and not here.
var table = []rule{
	// Context windows, Claude (input + output, tokens; H2.7a). Source:
	// Anthropic's models overview (docs "Models overview", "All models"
	// table) as read on 2026-11-20: 1M for the Claude 5 lines and for Opus
	// 4.6-4.8 / Sonnet 4.6, 200K for Opus 4 / 4.1 / 4.5, Sonnet 4 / 4.5 and
	// Haiku 4.5. Re-read that table when adding a row.
	window(claudeWindows, "claude-opus-4-6", 1_000_000),
	window(claudeWindows, "claude-opus-4-7", 1_000_000),
	window(claudeWindows, "claude-opus-4-8", 1_000_000),
	window(claudeWindows, "claude-sonnet-4-6", 1_000_000),
	window(claudeWindows, "claude-opus-4", 200_000),
	window(claudeWindows, "claude-sonnet-4", 200_000),
	window(claudeWindows, "claude-haiku-4", 200_000),
	window(claudeWindows, "claude-3", 200_000),
	window(claudeWindows, "claude-opus-5", 1_000_000),
	window(claudeWindows, "claude-sonnet-5", 1_000_000),
	window(claudeWindows, "claude-haiku-5", 1_000_000),
	window(claudeWindows, "claude-fable-5", 1_000_000),
	window(claudeWindows, "claude-mythos-5", 1_000_000),
	// A floor, not a fact about any model: no Claude model the table lists
	// has less than 200K, so an id this list does not know yet gets 200K. Too
	// small only makes the loop compact earlier than it had to; too large
	// would let a request overflow, which the reactive path then catches.
	window(claudeWindows, "claude-", 200_000),

	// Context window, every gpt-5 family slug on the subscription backend
	// (H2.7a). A deliberate lower bound, not the model's real limit: OpenAI's
	// API model page for gpt-5.5 (read 2026-11-20) states a 1 050 000 token
	// window and bills a prompt above 272 000 input tokens at twice the rate,
	// and 272 000 is the input window the Codex CLI used for gpt-5 on this
	// same subscription backend. What the subscription backend really accepts
	// for the slugs it lists today (gpt-5.5, gpt-5.4-mini; the openai
	// adapter's package doc, finding 4) was not measured. A bound that is too
	// low only compacts early; one that is too high is caught by the reactive
	// path on a context_length_exceeded refusal.
	window([]string{OpenAIResponses}, "gpt-5", 272_000),

	// Models over Chat Completions (H3.1b), read 2026-11-24. Only what is
	// asked when the provider's own model list does not answer.
	//
	//   - OpenAI model pages (developers.openai.com/api/docs/models/<id>):
	//     gpt-5, gpt-5-mini, gpt-5-nano and gpt-5.4-mini state a 400 000
	//     window and 272 000 maximum input; the other gpt-5 lines read (5.1,
	//     5.2, 5.4, 5.5, 5.6-sol) 400 000 or 1 050 000. The compaction
	//     threshold is about input, so the smallest input bound stands for the
	//     family, like the subscription backend's row above.
	//   - gpt-4.1 1 047 576, gpt-4o 128 000, o3 and o4-mini 200 000 (same
	//     pages). Only as such or as a dated snapshot: the pages of their
	//     variants were not read.
	//   - DeepSeek (api-docs.deepseek.com/quick_start/pricing and
	//     /api/list-models): context_window 1048576, max_output_tokens 393216,
	//     tool calls on both, images only on deepseek-flash.
	//   - Moonshot (platform.kimi.ai/docs/api/models-overview and
	//     /pricing/chat): kimi-k3 and kimi-k3.1-pro 1 048 576, kimi-k2.6 and
	//     kimi-k2.7-code 262 144. Image input is not stated per model there.
	onChat(prefix("gpt-5"), Caps{ContextWindow: 272_000}),
	onChat(dated("gpt-4.1"), Caps{ContextWindow: 1_047_576}),
	onChat(dated("gpt-4o"), Caps{ContextWindow: 128_000}),
	onChat(dated("o3"), Caps{ContextWindow: 200_000}),
	onChat(dated("o4-mini"), Caps{ContextWindow: 200_000}),
	onChat(dated("deepseek-flash"), Caps{ContextWindow: 1_048_576, MaxOutput: 393_216, ImageInput: Yes, Tools: Yes}),
	onChat(dated("deepseek-v4-pro"), Caps{ContextWindow: 1_048_576, MaxOutput: 393_216, ImageInput: No, Tools: Yes}),
	onChat(family("kimi-k3"), Caps{ContextWindow: 1_048_576}),
	onChat(family("kimi-k3.1-pro"), Caps{ContextWindow: 1_048_576}),
	onChat(family("kimi-k2.7-code"), Caps{ContextWindow: 262_144}),
	onChat(family("kimi-k2.6"), Caps{ContextWindow: 262_144}),

	// Image input (H2.9a-2). Sources, read 2026-11-22 - re-read them when
	// adding a family:
	//
	//   - Anthropic, build-with-claude/vision, "Availability": "Vision
	//     (images) is available on every model." Rule: every claude- id.
	//   - OpenAI, guides/images-vision: the models of its sizing, multiplier
	//     and tile tables - gpt-6-astra (its examples use gpt-6.2-astra),
	//     gpt-5.6-sol/terra/luna, gpt-5.5, gpt-5.4(-mini/-nano), gpt-5.2,
	//     gpt-5.1, gpt-5(-mini/-nano), gpt-4.1(-mini/-nano), gpt-4o(-mini),
	//     o4-mini, o1, o1-pro, o3. Rules: the gpt-5 and gpt-4.1 families whole
	//     (every gpt-5.x line the guide names is listed), gpt-4o, any
	//     gpt-6[.N]-astra; o1, o1-pro, o3 only as such or as a dated snapshot,
	//     because o1-mini and o3-mini are not in the guide (text only). Other
	//     gpt-6 lines (sol, luna, terra) are not named and stay unknown.
	seesImages(prefix("claude-")),
	seesImages(prefix("gpt-5")),
	seesImages(prefix("gpt-4.1")),
	seesImages(prefix("gpt-4o")),
	seesImages(prefix("o4-mini")),
	seesImages(dated("o1")),
	seesImages(dated("o1-pro")),
	seesImages(dated("o3")),
	seesImages(matching(`^gpt-6(\.[0-9]+)?-astra($|-)`)),

	// Image token cost (H2.9a-2). Sources, read 2026-11-22:
	//
	//   - Anthropic, build-with-claude/vision: ceil(w/28) * ceil(h/28) visual
	//     tokens. Downscaling to a model's token budget is not modelled, so
	//     the estimate never falls below the real cost.
	//   - OpenAI, guides/images-vision, patch models: ceil(w/32) * ceil(h/32)
	//     patches times the model's multiplier, rounded up. The patch budgets
	//     (2,500 at high, 6,144, 10,000 at original) never bind on an image
	//     tools prepared (49*49 = 2,401 patches at most) and are not modelled
	//     either.
	//   - OpenAI, tile models at high/auto detail (the adapter sends auto):
	//     fit in 2048x2048, shortest side to 768, then base + tiles of 512 px
	//     times the per-tile cost.
	//
	// Claude by name wherever it stands ("us.anthropic.claude-..."), before
	// any other row.
	imageCost(containing("claude"), ImageCost{Kind: ImageCostPatch28}),
	// Patch models and their multipliers.
	imageCost(family("gpt-6-astra"), patch32(120)),
	imageCost(family("gpt-5.6-sol"), patch32(120)),
	imageCost(family("gpt-5.6-terra"), patch32(120)),
	imageCost(family("gpt-5.6-luna"), patch32(120)),
	imageCost(family("gpt-5.5"), patch32(120)),
	imageCost(family("gpt-5.4-mini"), patch32(120)),
	imageCost(family("gpt-5.4-nano"), patch32(120)),
	imageCost(family("gpt-5.4"), patch32(120)),
	imageCost(family("gpt-5.2"), patch32(120)),
	imageCost(family("gpt-5-mini"), patch32(120)),
	imageCost(family("gpt-5-nano"), patch32(150)),
	imageCost(family("gpt-4.1-mini"), patch32(162)),
	imageCost(family("gpt-4.1-nano"), patch32(246)),
	imageCost(family("o4-mini"), patch32(172)),
	// Tile models: base and per-tile tokens.
	imageCost(family("gpt-5.1"), tiles(70, 140)),
	imageCost(family("gpt-5"), tiles(70, 140)),
	imageCost(family("gpt-4o-mini"), tiles(2833, 5667)),
	imageCost(family("gpt-4o"), tiles(85, 170)),
	imageCost(family("gpt-4.1"), tiles(85, 170)),
	imageCost(family("o1-pro"), tiles(75, 150)),
	imageCost(family("o1"), tiles(75, 150)),
	imageCost(family("o3"), tiles(75, 150)),

	// Reasoning effort, every model the Anthropic model list returns: the
	// list itself carries no effort levels, so the catalog has offered these
	// for all of them, whatever the id. Moved here from modelcatalog as it
	// was; no document is recorded for it, and no default is known.
	{pattern: anyModel(), only: []string{AnthropicMessages},
		caps: Caps{Reasoning: Reasoning{Efforts: []string{"low", "medium", "high", "xhigh", "max"}}}},
}
