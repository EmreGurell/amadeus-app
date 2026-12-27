package engine

import (
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// ExternalTools is a session's slot for tools that come from outside the
// native tool set: today the agent's external MCP servers in the gateway's
// native main chat (H3.6h). It is handed to Build (Request.ExternalTools)
// empty and filled once, after Build, with Install: preparing those tools
// means starting servers, which can take a minute, and the turn has to be
// running (stoppable, streaming) while it does - Build answers before the
// stream opens. The loop reads its tool list on every request, so tools
// installed before Run are on the first one.
//
// The slot is also the session gate's external classifier: it answers for
// the tools it installed, through the classifier Install was given, and for
// nothing else (an uninstalled slot answers nothing, so the gate classifies
// every call as it did without one).
//
// ToolSearch (H2.9d, set by the caller before Install) decides whether the
// installed tools are deferred: off the tool list, found with ToolSearch and
// called through CallTool (tools.ToolSearch). The decision is made once per
// chat, not per turn: the first turn with external tools decides by the auto
// rule and the caller records it (Decision), and every later turn hands the
// record back as Prior, so the chat's tool list keeps its shape however the
// tool set changes (a history that names tools the list no longer has breaks
// providers and the prompt cache). The ToolSearch mode on or off overrides the
// record, and what it forces is not recorded.
type ExternalTools struct {
	ToolSearch ToolSearchMode
	// Prior is the chat's recorded decision, set by the caller before Install:
	// true deferred, false direct, nil none yet.
	Prior *bool
	// NoRecord is set by the caller when the record could not be read: with no
	// Prior the turn decides by the auto rule and Decision never asks for it to
	// be recorded.
	NoRecord bool

	mu         sync.RWMutex
	registry   *tools.Registry
	spill      func() tools.SpillTarget
	classifier approval.ExternalClassifier
	names      map[string]bool
	installed  bool
	deferred   bool
	fresh      bool
}

// ToolSearchMode is when a native main chat defers its external MCP tools
// (H2.9d, the gateway's -tool-search flag).
type ToolSearchMode string

const (
	// ToolSearchAuto defers when the external tools are many or large
	// (ToolSearchMinTools, ToolSearchMinSchemaChars). The zero value is auto.
	ToolSearchAuto ToolSearchMode = "auto"
	// ToolSearchOn defers whenever there is an external tool.
	ToolSearchOn ToolSearchMode = "on"
	// ToolSearchOff never defers: every external schema is on the list, as
	// before H2.9d.
	ToolSearchOff ToolSearchMode = "off"
)

// The auto threshold: this many external tools, or this many characters of
// their names, descriptions and schemas together (the measure mcpbridge's
// 256 KiB limit uses, in runes). Below both, sending the schemas costs less
// than the two-step search a model then has to make.
const (
	ToolSearchMinTools       = 10
	ToolSearchMinSchemaChars = 12_000
)

// ParseToolSearchMode reads the flag's value; empty is auto.
func ParseToolSearchMode(s string) (ToolSearchMode, error) {
	switch m := ToolSearchMode(strings.TrimSpace(s)); m {
	case "", ToolSearchAuto:
		return ToolSearchAuto, nil
	case ToolSearchOn, ToolSearchOff:
		return m, nil
	}
	return "", fmt.Errorf("bilinmeyen tool-search değeri %q (auto, on ya da off)", s)
}

// defers reports whether mode defers set.
func (mode ToolSearchMode) defers(set []tools.Tool) bool {
	switch mode {
	case ToolSearchOff:
		return false
	case ToolSearchOn:
		return len(set) > 0
	}
	if len(set) >= ToolSearchMinTools {
		return true
	}
	chars := 0
	for _, t := range set {
		s := t.Schema()
		chars += utf8.RuneCountInString(s.Name) + utf8.RuneCountInString(s.Description) + utf8.RuneCount(s.Parameters)
	}
	return chars >= ToolSearchMinSchemaChars
}

// Deferred reports whether Install deferred the tools it installed.
func (x *ExternalTools) Deferred() bool {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.deferred
}

// Decision is what Install decided: deferred, and fresh when the decision is
// new and the caller is to record it for the chat's later turns (the auto
// rule decided, over at least one external tool, with no record to follow and
// no flag forcing the shape).
func (x *ExternalTools) Decision() (deferred, fresh bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.deferred, x.fresh
}

// decide is the turn's decision over added, the external tools installed:
// the flag first, then the chat's record, then the auto rule.
func (x *ExternalTools) decide(added []tools.Tool) (deferred, fresh bool) {
	switch x.ToolSearch {
	case ToolSearchOff:
		return false, false
	case ToolSearchOn:
		// Forced on defers whenever there is a tool; a chat the record holds
		// deferred keeps its two proxy tools with none.
		return len(added) > 0 || (x.Prior != nil && *x.Prior), false
	}
	if x.Prior != nil {
		return *x.Prior, false
	}
	return x.ToolSearch.defers(added), len(added) > 0 && !x.NoRecord
}

// bind is Build's part: the session's registry the tools are added to, and
// where a long result of theirs is spilled.
func (x *ExternalTools) bind(registry *tools.Registry, spill func() tools.SpillTarget) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.registry, x.spill = registry, spill
}

// Spill is the session's spill target: where an external tool writes the
// whole of a result too long for the model (tools.HeadTail). Empty before
// Build bound the slot, or when the session has no spill directory.
func (x *ExternalTools) Spill() tools.SpillTarget {
	x.mu.RLock()
	defer x.mu.RUnlock()
	if x.spill == nil {
		return tools.SpillTarget{}
	}
	return x.spill()
}

// Install adds ts at the end of the session's tool list, in the order given
// (the caller's order is the prompt cache's: it must not depend on the order
// a server listed its tools in), with classifier answering for them at the
// gate. A tool whose name is already taken (a native tool's, or an earlier
// one of ts) is not added and is named in skipped. Install runs once, before
// the loop runs; a second call, or one before Build, is an error.
//
// When x.ToolSearch defers the tools that are added (H2.9d), they are
// registered deferred instead (tools.Registry.RegisterDeferred), and
// ToolSearch and CallTool go at the end of the list in their place; the
// classifier answers for the deferred tools by their own names all the same.
// No tool added and no deferred decision on record: the list is what it was.
func (x *ExternalTools) Install(classifier approval.ExternalClassifier, ts []tools.Tool) (skipped []string, err error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.registry == nil {
		return nil, fmt.Errorf("engine: dış araçlar Build'den önce kurulamaz")
	}
	if x.installed {
		return nil, fmt.Errorf("engine: dış araçlar zaten kuruldu")
	}
	x.installed = true
	if classifier == nil || len(ts) == 0 {
		// No external tool this turn. A chat recorded as deferred keeps its two
		// proxy tools, with an empty catalog: the list does not change shape.
		if x.deferred, x.fresh = x.decide(nil); x.deferred {
			x.registry.Register(tools.NewToolSearch(nil))
			x.registry.Register(tools.NewCallTool())
		}
		return nil, nil
	}
	x.names = make(map[string]bool, len(ts))
	var added []tools.Tool
	for _, t := range ts {
		name := t.Name()
		if _, taken := x.registry.Get(name); taken || x.names[name] || name == "" ||
			name == tools.ToolToolSearch || name == tools.ToolCallTool {
			skipped = append(skipped, name)
			continue
		}
		added = append(added, t)
		x.names[name] = true
	}
	x.deferred, x.fresh = x.decide(added)
	for _, t := range added {
		if x.deferred {
			x.registry.RegisterDeferred(t)
		} else {
			x.registry.Register(t)
		}
	}
	if x.deferred {
		x.registry.Register(tools.NewToolSearch(x.registry.Deferred()))
		x.registry.Register(tools.NewCallTool())
	}
	x.classifier = classifier
	return skipped, nil
}

// ClassifyExternal implements approval.ExternalClassifier: only a call of a
// tool this slot installed is the classifier's to answer.
func (x *ExternalTools) ClassifyExternal(call tools.Call) (approval.Request, bool) {
	x.mu.RLock()
	classifier, ours := x.classifier, x.names[call.Name]
	x.mu.RUnlock()
	if !ours || classifier == nil {
		return approval.Request{}, false
	}
	return classifier.ClassifyExternal(call)
}
