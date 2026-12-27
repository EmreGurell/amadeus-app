package approval

// The parts of a Bash chain's card (K2). The card stays one card - the chain
// runs as one call - but it says, for each command, whether it is already
// allowed, needs this approval, or can only ever be approved once. The
// permission rule itself does not change: every command is judged alone
// (planBash, permittedBy), and a standing permission is written only for a
// command's own signature.

import (
	"strings"

	"amadeus/internal/harness/tools"
)

// PartStatus is the state of one command of a Bash chain on its card.
type PartStatus string

const (
	// PartAllowed: already permitted - a standing permission, a session
	// grant, a pre-approval or an allow rule covers it.
	PartAllowed PartStatus = "allowed"
	// PartNeedsApproval: asks now and may carry a standing permission.
	PartNeedsApproval PartStatus = "needs_approval"
	// PartOnceOnly: asks now and never carries a standing permission (rm and
	// the like, privilege, re-interpreters, a part the parser cannot prove,
	// a cd out of scope). Reason says why.
	PartOnceOnly PartStatus = "once_only"
)

// Part is one command of a Bash chain on its card: the command as written,
// its state, and why - once only, or needs_approval because an ask rule or a
// protected path holds it ("kural <id> (ask)", "korumalı yol <id>").
type Part struct {
	Command string     `json:"command"`
	Status  PartStatus `json:"status"`
	Reason  string     `json:"reason,omitempty"`
}

// CardParts returns the parts of a Bash request that runs more than one
// command (one per signature, in order - the H5.1b split), and why "always"
// is not offered on its card ("" when it is). A request that runs one
// command, and every other tool, has no parts: its card is what it was.
//
// The states are the ones pinned when the gate prepared the card
// (Gate.pinParts: its root, grants, rules and protected paths at that
// moment). A request with no pinned parts (read back from disk) knows no
// grants, so no part is shown allowed.
func CardParts(req Request) ([]Part, string) {
	if req.External || tools.CanonicalToolName(req.Tool) != tools.ToolBash {
		return nil, ""
	}
	if req.parts != nil {
		return append([]Part(nil), req.parts...), req.partsWhy
	}
	g := req.gate
	root := ""
	if g != nil {
		root = g.workdir
	}
	plan := planBash(bashCommand(req), req.CommandWorkdir, root)
	if len(plan.signatures) < 2 {
		return nil, ""
	}
	var snap *ruleSnapshot
	if g != nil {
		snap = g.ruleSnapshot()
	}
	parts := g.partStates(snap, plan, nil, "")
	return parts, alwaysUnavailable(req, parts, plan)
}

// partStates are the parts of plan: once_only for a part that never carries
// a standing permission, needs_approval for a part held by an ask rule or a
// protected path (held[i], or all for every part) whatever grant covers it,
// allowed for one a grant or an allow rule covers (g may be nil: none), and
// needs_approval otherwise.
func (g *Gate) partStates(snap *ruleSnapshot, plan bashPlan, held map[int]string, all string) []Part {
	parts := make([]Part, len(plan.signatures))
	for i := range plan.signatures {
		command := partText(plan, i)
		why := plan.global
		if why == "" && i < len(plan.reasons) {
			why = plan.reasons[i]
		}
		hold := held[i]
		if hold == "" {
			hold = all
		}
		switch {
		case why != "":
			parts[i] = Part{Command: command, Status: PartOnceOnly, Reason: partReason(why)}
		case hold != "":
			parts[i] = Part{Command: command, Status: PartNeedsApproval, Reason: hold}
		case g != nil && g.partPermitted(snap, plan, i):
			parts[i] = Part{Command: command, Status: PartAllowed}
		default:
			parts[i] = Part{Command: command, Status: PartNeedsApproval}
		}
	}
	return parts
}

// partText is part i's command as written (its signature when not known).
func partText(plan bashPlan, i int) string {
	if i < len(plan.texts) && plan.texts[i] != "" {
		return plan.texts[i]
	}
	return plan.signatures[i]
}

// pinParts fixes a Bash chain's card on req as the gate reads it now (K2):
// the parts with their states and why "always" is not offered (CardParts
// shows them), and the signatures the card asks for (AskSignatures) - every
// part but an allowed one - which are all a session or always answer grants.
// An answer given later (a permission withdrawn while the card waits, a
// restart in between) changes neither. hits are the protected paths still
// asking in this turn.
func (g *Gate) pinParts(snap *ruleSnapshot, req *Request, hits []protectedHit) {
	if req.External || tools.CanonicalToolName(req.Tool) != tools.ToolBash || len(req.Signatures) < 2 {
		return
	}
	command := bashCommand(*req)
	plan := planBash(command, req.CommandWorkdir, g.workdir)
	if len(plan.signatures) != len(req.Signatures) {
		// Parts and signatures do not line up: no parts, and the card asks
		// for every signature (as before K2).
		req.AskSignatures = append([]string{}, req.Signatures...)
		return
	}
	held, all := heldParts(snap, plan, command, hits, req.Rule)
	parts := g.partStates(snap, plan, held, all)
	req.parts, req.partsWhy = parts, alwaysUnavailable(*req, parts, plan)
	req.AskSignatures = make([]string, 0, len(req.Signatures))
	for i, s := range req.Signatures {
		same := tools.CanonicalSignature(tools.BashSignature(plan.signatures[i])) == tools.CanonicalSignature(s)
		if same && parts[i].Status == PartAllowed {
			continue
		}
		req.AskSignatures = append(req.AskSignatures, s)
	}
}

// grantSignatures are the signatures a session or always answer on req
// grants: a Bash chain's pinned AskSignatures, every signature otherwise (and
// for a chain read back from a file written before they were pinned).
func grantSignatures(req Request) []string {
	if req.AskSignatures == nil || req.External || tools.CanonicalToolName(req.Tool) != tools.ToolBash || len(req.Signatures) < 2 {
		return req.Signatures
	}
	return req.AskSignatures
}

// heldParts are the parts an ask rule or a protected path holds (K2): each
// asks whatever grant covers its signature. held[i] says why part i is held.
// A protected path is placed in the part whose text holds the command naming
// it (protectedHit.at); one that cannot be placed, or a deciding rule no part
// can be tied to (decided), holds every part (all): the safe side.
func heldParts(snap *ruleSnapshot, plan bashPlan, command string, hits []protectedHit, decided string) (map[int]string, string) {
	held := map[int]string{}
	all := ""
	spans := partSpans(command, plan)
	for _, h := range hits {
		if !h.asks() {
			continue
		}
		why := "korumalı yol " + h.row.ID
		placed := false
		for i, sp := range spans {
			if sp[0] >= 0 && h.at >= sp[0] && h.at < sp[1] {
				if held[i] == "" {
					held[i] = why
				}
				placed = true
			}
		}
		if !placed && all == "" {
			all = why
		}
	}
	var asks []*Rule
	if snap != nil {
		for k := range snap.rules {
			if r := &snap.rules[k]; r.Decision == RuleAsk && r.Tool == tools.ToolBash {
				asks = append(asks, r)
			}
		}
	}
	if len(asks) > 0 {
		for i := range plan.signatures {
			if held[i] != "" {
				continue
			}
			argvs, _ := ruleCommands(partText(plan, i))
		rules:
			for _, r := range asks {
				for _, argv := range argvs {
					if r.matchesArgv(argv) {
						held[i] = "kural " + r.ID + " (ask)"
						break rules
					}
				}
			}
		}
	}
	if decided != "" && len(held) == 0 && all == "" {
		all = "kural " + decided + " (ask)"
		if id, ok := strings.CutPrefix(decided, protectedRulePrefix); ok {
			all = "korumalı yol " + id
		}
	}
	return held, all
}

// partSpans are where each part's text stands in command, in order ([-1 -1]
// when it is not found); parts that share one text (the commands of one
// segment) share its span.
func partSpans(command string, plan bashPlan) [][2]int {
	spans := make([][2]int, len(plan.signatures))
	cursor := 0
	for i := range spans {
		spans[i] = [2]int{-1, -1}
		if i >= len(plan.texts) || plan.texts[i] == "" {
			continue
		}
		text := plan.texts[i]
		if i > 0 && text == plan.texts[i-1] && spans[i-1][0] >= 0 {
			spans[i] = spans[i-1]
			continue
		}
		j := strings.Index(command[cursor:], text)
		if j < 0 {
			continue
		}
		spans[i] = [2]int{cursor + j, cursor + j + len(text)}
		cursor = spans[i][1]
	}
	return spans
}

// alwaysUnavailable is why a chain's card offers no "always": the rule or
// protected path that raised it, else the first once-only part.
func alwaysUnavailable(req Request, parts []Part, plan bashPlan) string {
	if id, ok := strings.CutPrefix(req.Rule, protectedRulePrefix); ok {
		return "korumalı yol " + id + " her seferinde sorulur"
	}
	if req.Rule != "" {
		return "kural " + req.Rule + " (ask) her seferinde sorar"
	}
	for _, p := range parts {
		if p.Status == PartOnceOnly {
			return p.Command + ": " + p.Reason
		}
	}
	if plan.once {
		return partReason(plan.why)
	}
	return ""
}

// PartsLine is the parts in words, for the card's text line:
// "ls: izinli · rm -rf x: yalnız bu sefer (silme komutu kalıcı izin almaz)"
// and, when "always" is not offered, why.
func PartsLine(parts []Part, alwaysUnavailable string) string {
	items := make([]string, 0, len(parts)+1)
	for _, p := range parts {
		switch p.Status {
		case PartAllowed:
			items = append(items, p.Command+": izinli")
		case PartNeedsApproval:
			item := p.Command + ": onay gerekiyor"
			if p.Reason != "" {
				item += " (" + p.Reason + ")"
			}
			items = append(items, item)
		default:
			item := p.Command + ": yalnız bu sefer"
			if p.Reason != "" {
				item += " (" + p.Reason + ")"
			}
			items = append(items, item)
		}
	}
	if alwaysUnavailable != "" {
		items = append(items, "Her zaman sunulmuyor: "+alwaysUnavailable)
	}
	return strings.Join(items, " · ")
}

// partReason is a once-only reason in the words of the card: the programs
// that never carry a standing permission are named by what they do.
func partReason(why string) string {
	program, ok := strings.CutSuffix(why, ": kalıcı izne dönüşemez")
	if !ok {
		return why
	}
	switch program {
	case "rm", "rmdir", "unlink", "shred", "wipefs":
		return "silme komutu kalıcı izin almaz"
	case "chmod", "chown", "chgrp":
		return "izin ya da sahiplik değiştiren komut kalıcı izin almaz"
	case "kill", "pkill", "killall":
		return "süreç sonlandıran komut kalıcı izin almaz"
	case "shutdown", "reboot", "halt", "poweroff":
		return "sistemi kapatan komut kalıcı izin almaz"
	case "dd", "mkfs", "truncate", "diskutil":
		return "disk ya da dosya içeriğini ezen komut kalıcı izin almaz"
	}
	if strings.HasPrefix(program, "mkfs.") {
		return "disk ya da dosya içeriğini ezen komut kalıcı izin almaz"
	}
	return program + " kalıcı izin almaz"
}

// partPermitted reports whether command i of plan is already permitted: a
// standing permission, a session grant, a pre-approval or an allow rule.
func (g *Gate) partPermitted(snap *ruleSnapshot, plan bashPlan, i int) bool {
	signature := tools.BashSignature(plan.signatures[i])
	g.mu.Lock()
	ok := g.hasPermission(signature)
	g.mu.Unlock()
	return ok || allowRuleFor(snap, tools.ToolBash, plan, i, signature) != ""
}

// WithoutTurnReads is for a gate whose turns end without it being told (a
// raw /v1/mcp session, K4 fix 2): it remembers no approved environment file
// read, so each read asks. A gate built for one turn, or one whose caller
// calls ForgetTurnReads as each turn starts, leaves it off.
func WithoutTurnReads() Option {
	return func(g *Gate) { g.noTurnReads = true }
}

// ForgetTurnReads ends the turn for the environment file reads approved in
// it (K4): the next read of the same file asks again. A gate built for one
// turn (every gateway turn, bridged Claude/Codex included) never needs it; a
// gate that outlives turns (amadeus chat and its bridge) calls it as each
// turn starts. One that outlives turns nobody reports (raw /v1/mcp) is built
// WithoutTurnReads instead.
func (g *Gate) ForgetTurnReads() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.turnReads = nil
}

// rememberReads records the environment files a card approved reading in
// this turn. A path that holds no real place (a directory not known) is not
// remembered: it could be any file.
func (g *Gate) rememberReads(paths []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.noTurnReads {
		// No known turn to hold them for (WithoutTurnReads).
		return
	}
	for _, p := range paths {
		if strings.ContainsRune(p, 0) {
			continue
		}
		if g.turnReads == nil {
			g.turnReads = map[string]bool{}
		}
		g.turnReads[p] = true
	}
}

// unreadThisTurn drops the environment file reads already approved in this
// turn from hits, and returns the files the rest read (resolved), for the
// card to remember once approved.
func (g *Gate) unreadThisTurn(hits []protectedHit) ([]protectedHit, []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]protectedHit, 0, len(hits))
	var paths []string
	for _, h := range hits {
		if h.row.Class == tools.PathReadAsk && h.asks() {
			if h.real != "" && g.turnReads[h.real] {
				continue
			}
			paths = appendUnique(paths, h.real)
		}
		out = append(out, h)
	}
	return out, paths
}
