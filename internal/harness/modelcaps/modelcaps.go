// Package modelcaps is what Amadeus knows about models (H3.1a): the facts that
// belong to a model rather than to an adapter's code, in one embedded table
// (table.go) and one resolution order (resolve.go).
//
// harness.Capabilities stays separate on purpose: it says what one configured
// adapter sends and parses, this says what the model behind it takes. A
// feature needs both.
//
// A leaf package (standard library only), so the loop, the adapters, the
// engine and the model catalog can all ask it without an import cycle.
package modelcaps

import "slices"

// Support is a yes/no fact that may also be unknown. The zero value is
// unknown, never "no".
type Support int

const (
	Unknown Support = iota
	No
	Yes
)

// SupportOf is a known answer.
func SupportOf(on bool) Support {
	if on {
		return Yes
	}
	return No
}

// ImageCostKind is how a model charges for an image.
type ImageCostKind int

const (
	// ImageCostUnknown: the caller applies its own cautious estimate.
	ImageCostUnknown ImageCostKind = iota
	// ImageCostPatch28: ceil(w/28) * ceil(h/28) tokens.
	ImageCostPatch28
	// ImageCostPatch32: ceil(w/32) * ceil(h/32) patches times MulPct/100,
	// rounded up.
	ImageCostPatch32
	// ImageCostTiles: Base plus Tile for every 512 px tile of the image
	// fitted to 2048x2048 and then to a shortest side of 768.
	ImageCostTiles
)

// ImageCost is the parameters of a model's image token cost. Only the
// formula's inputs live here; the arithmetic is the loop's (harness/media.go).
type ImageCost struct {
	Kind ImageCostKind
	// MulPct is a patch32 model's multiplier in hundredths, so the estimate
	// stays integer arithmetic.
	MulPct int
	// Base and Tile are a tile model's base and per-tile tokens.
	Base, Tile int
}

// Reasoning is the effort levels a model takes. Efforts nil is unknown; empty
// and non-nil says it takes none. Default "" is unknown.
type Reasoning struct {
	Efforts []string
	Default string
}

func (r Reasoning) known() bool { return r.Efforts != nil || r.Default != "" }

// maxEffortName bounds an effort level's name; every documented one is a
// short word ("minimal", "xhigh").
const maxEffortName = 32

// EffortName reports whether s has the shape of an effort level: 1 to 32
// ASCII letters, digits, '-' or '_'. A level is only ever sent, offered or
// echoed in this shape, whatever a model list or a client says (H3.6d).
func EffortName(s string) bool {
	if s == "" || len(s) > maxEffortName {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// Offered is the effort levels a person may choose for the model: the stated
// list's well-shaped names (EffortName), in its order, once each. Nil when
// none is stated (unknown, or a list said to be "every level", which no
// layer reads as a list).
func (r Reasoning) Offered() []string {
	var out []string
	for _, e := range r.Efforts {
		if EffortName(e) && !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out
}

// OfferedDefault is the stated default when it is one of Offered, else "".
func (r Reasoning) OfferedDefault() string {
	if slices.Contains(r.Offered(), r.Default) {
		return r.Default
	}
	return ""
}

// PromptCacheStyle is how a model's prompt cache is used.
type PromptCacheStyle int

const (
	PromptCacheUnknown PromptCacheStyle = iota
	// PromptCacheNone: the model has no prompt cache.
	PromptCacheNone
	// PromptCacheExplicit: the request marks breakpoints.
	PromptCacheExplicit
	// PromptCacheAutomatic: the backend caches by itself.
	PromptCacheAutomatic
)

// Caps is what is known about one model. Every field's zero value means
// "not known"; what an unknown field is treated as is the reader's policy
// (an unknown ImageInput is not shown images, an unknown Tools is offered
// them).
type Caps struct {
	// ContextWindow is the window in tokens (input + output).
	ContextWindow int
	// MaxOutput is the most tokens one answer may have.
	MaxOutput   int
	ImageInput  Support
	ImageCost   ImageCost
	Tools       Support
	Reasoning   Reasoning
	PromptCache PromptCacheStyle
}

// Field names a Caps field, as a bit.
type Field uint

const (
	FieldContextWindow Field = 1 << iota
	FieldMaxOutput
	FieldImageInput
	FieldImageCost
	FieldTools
	FieldReasoning
	FieldPromptCache
)

// Known is the set of fields c has an answer for.
func (c Caps) Known() Field {
	var f Field
	set := func(known bool, bit Field) {
		if known {
			f |= bit
		}
	}
	set(c.ContextWindow > 0, FieldContextWindow)
	set(c.MaxOutput > 0, FieldMaxOutput)
	set(c.ImageInput != Unknown, FieldImageInput)
	set(c.ImageCost.Kind != ImageCostUnknown, FieldImageCost)
	set(c.Tools != Unknown, FieldTools)
	set(c.Reasoning.known(), FieldReasoning)
	set(c.PromptCache != PromptCacheUnknown, FieldPromptCache)
	return f
}

// Or is c with every field it does not know taken from lower. Reasoning and
// ImageCost move whole: one layer's effort list with another's default, or one
// cost formula with another's figures, would be a fact nobody stated.
func (c Caps) Or(lower Caps) Caps {
	have := c.Known()
	if have&FieldContextWindow == 0 {
		c.ContextWindow = max(lower.ContextWindow, 0)
	}
	if have&FieldMaxOutput == 0 {
		c.MaxOutput = max(lower.MaxOutput, 0)
	}
	if have&FieldImageInput == 0 {
		c.ImageInput = lower.ImageInput
	}
	if have&FieldImageCost == 0 {
		c.ImageCost = lower.ImageCost
	}
	if have&FieldTools == 0 {
		c.Tools = lower.Tools
	}
	if have&FieldReasoning == 0 {
		c.Reasoning = Reasoning{Efforts: slices.Clone(lower.Reasoning.Efforts), Default: lower.Reasoning.Default}
	}
	if have&FieldPromptCache == 0 {
		c.PromptCache = lower.PromptCache
	}
	return c
}

// only is c without the fields outside want.
func (c Caps) only(want Field) Caps {
	if want&FieldContextWindow == 0 {
		c.ContextWindow = 0
	}
	if want&FieldMaxOutput == 0 {
		c.MaxOutput = 0
	}
	if want&FieldImageInput == 0 {
		c.ImageInput = Unknown
	}
	if want&FieldImageCost == 0 {
		c.ImageCost = ImageCost{}
	}
	if want&FieldTools == 0 {
		c.Tools = Unknown
	}
	if want&FieldReasoning == 0 {
		c.Reasoning = Reasoning{}
	}
	if want&FieldPromptCache == 0 {
		c.PromptCache = PromptCacheUnknown
	}
	return c
}

// Query names a model as one adapter is asked for it. Adapter is the
// adapter's name (harness.ProviderInfo.Name); "" when the question is about
// the name alone.
type Query struct {
	Adapter string
	Model   string
}

// Lookup is what the embedded table says about q, field by field: for each
// field the first matching row that states it.
func Lookup(q Query) Caps {
	if form, ok := readAs[q.Adapter]; ok {
		q.Model = form.of(q.Model)
	}
	var c Caps
	for i := range table {
		if table[i].matches(q) {
			c = c.Or(table[i].caps)
		}
	}
	return c
}
