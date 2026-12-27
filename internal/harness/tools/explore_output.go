package tools

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"amadeus/internal/redact"
)

// The Explore tool's answer: one JSON object, at most exploreMaxOutputBytes,
// always valid JSON. Text inside it (summary, quotes, notes) is what another
// model wrote; the tool description says so.

// Status of a search.
const (
	ExploreStatusOK      = "ok"
	ExploreStatusPartial = "partial"
	ExploreStatusFailed  = "failed"
)

// Why a search ended.
const (
	ExploreExitCompleted   = "completed"
	ExploreExitTimeout     = "timeout"
	ExploreExitTurnLimit   = "turn_limit"
	ExploreExitInterrupted = "interrupted"
	ExploreExitNoModel     = "no_model"
	ExploreExitError       = "error"
)

const exploreMaxOutputBytes = 8 << 10

// ExploreOutput is the tool's result, in the order the fields are written.
type ExploreOutput struct {
	Status   string           `json:"status"`
	Summary  string           `json:"summary"`
	Findings []ExploreFinding `json:"findings"`
	NotFound []string         `json:"not_found"`
	Searched string           `json:"searched"`
	Verified int              `json:"verified"`
	// Unverified counts the findings whose quote could not be checked; they are
	// in Findings with verified false.
	Unverified int `json:"unverified"`
	// Dropped counts the findings thrown away because they pointed outside the
	// root or at a secret file.
	Dropped int `json:"dropped"`
	// Trimmed counts the findings left out to keep the answer under the size
	// limit (unverified ones first). Absent when none were.
	Trimmed    int    `json:"trimmed,omitempty"`
	Model      string `json:"model"`
	Brand      string `json:"account_brand"`
	Attempts   int    `json:"attempts"`
	ExitReason string `json:"exit_reason"`
	DurationMS int64  `json:"duration_ms"`
	// Note says in a sentence what the caller should know, set for a search that
	// did not complete. Absent otherwise.
	Note string `json:"note,omitempty"`

	// The internet search (where=web, H3.5a) is written by exploreWebMarshal in a
	// shape of its own; these never reach the project answer's JSON, so it stays
	// byte for byte what it was.
	Where     string          `json:"-"`
	Sources   []ExploreSource `json:"-"`
	QueryNote string          `json:"-"`
}

// exploreMarshal renders o within the size limit and always as valid JSON.
// Every piece of metadata is cut first (the model name is a local account's own
// text). Over the limit, unverified findings go first (last first), then
// verified ones, then the long texts are cut, and the count of findings left out
// is written in Trimmed. If even that is not enough, a minimal object is the
// answer.
func exploreMarshal(o ExploreOutput) string {
	if o.Where == ExploreWhereWeb {
		return exploreWebMarshal(o)
	}
	o = exploreMasked(o)
	if o.Findings == nil {
		o.Findings = []ExploreFinding{}
	}
	if o.NotFound == nil {
		o.NotFound = []string{}
	}
	o.Model = exploreClipRunes(o.Model, exploreModelMax)
	o.Brand = exploreClipRunes(o.Brand, exploreBrandMax)
	o.Note = exploreClipRunes(o.Note, exploreNoteMax)
	render := func() (string, bool) {
		b, err := json.Marshal(o)
		if err != nil {
			return "", false
		}
		return string(b), len(b) <= exploreMaxOutputBytes
	}
	if s, ok := render(); ok {
		return s
	}
	for len(o.Findings) > 0 {
		drop := -1
		for i := len(o.Findings) - 1; i >= 0; i-- {
			if !o.Findings[i].Verified {
				drop = i
				break
			}
		}
		if drop < 0 {
			drop = len(o.Findings) - 1
		}
		o.Findings = append(o.Findings[:drop:drop], o.Findings[drop+1:]...)
		o.Trimmed++
		if s, ok := render(); ok {
			return s
		}
	}
	for _, n := range []int{1000, 500, 200, 0} {
		o.Summary = exploreClipRunes(o.Summary, n)
		o.Searched = exploreClipRunes(o.Searched, n)
		o.Note = exploreClipRunes(o.Note, n)
		if len(o.NotFound) > 3 {
			o.NotFound = o.NotFound[:3]
		}
		if s, ok := render(); ok {
			return s
		}
	}
	// The floor: only short, bounded fields, so it is small by construction.
	floor := ExploreOutput{
		Status: o.Status, Findings: []ExploreFinding{}, NotFound: []string{}, Verified: o.Verified, Unverified: o.Unverified,
		Dropped: o.Dropped, Trimmed: o.Trimmed, Model: o.Model, Brand: o.Brand, Attempts: o.Attempts,
		ExitReason: o.ExitReason, DurationMS: o.DurationMS, Note: "çıktı boyut sınırını aştı, içerik atıldı",
	}
	if b, err := json.Marshal(floor); err == nil && len(b) <= exploreMaxOutputBytes {
		return string(b)
	}
	return exploreFloorJSON
}

// exploreMasked is o with every text a worker wrote run through the gateway's
// own masking (internal/redact), before the size limit is applied: a credential
// a worker copied from a file never reaches the main model, whatever the card
// or the gate said. The caller's value is not changed.
func exploreMasked(o ExploreOutput) ExploreOutput {
	o.Summary = redact.Text(o.Summary)
	o.Searched = redact.Text(o.Searched)
	o.Note = redact.Text(o.Note)
	if o.NotFound != nil {
		masked := make([]string, len(o.NotFound))
		for i, s := range o.NotFound {
			masked[i] = redact.Text(s)
		}
		o.NotFound = masked
	}
	if o.Findings != nil {
		masked := make([]ExploreFinding, len(o.Findings))
		for i, f := range o.Findings {
			f.Quote, f.Note = redact.Text(f.Quote), redact.Text(f.Note)
			masked[i] = f
		}
		o.Findings = masked
	}
	return o
}

// exploreFloorJSON is the answer when nothing else fits: constant, valid, small.
const exploreFloorJSON = `{"status":"failed","summary":"","findings":[],"not_found":[],"searched":"","verified":0,"unverified":0,"dropped":0,"model":"","account_brand":"","attempts":0,"exit_reason":"error","duration_ms":0}`

// exploreClipRunes cuts s to at most n bytes on a rune boundary.
func exploreClipRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.TrimSpace(s[:n])
}

// exploreWorkerResult is the worker's ReturnResult arguments, as the fixed
// schema describes them.
type exploreWorkerResult struct {
	Summary  string              `json:"summary"`
	Findings []exploreRawFinding `json:"findings"`
	NotFound []string            `json:"not_found"`
	Searched string              `json:"searched"`
}

// exploreFailure is the answer of a search that gave no result.
func exploreFailure(exit, note string) ExploreOutput {
	return ExploreOutput{Status: ExploreStatusFailed, ExitReason: exit, Note: note}
}
