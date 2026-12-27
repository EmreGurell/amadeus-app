package main

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"amadeus/internal/chatjournal"
)

// The two sources do not share item ids: the backend row of an assistant item
// is named after the first stream event that built it (turn:<turn>:<event seq>)
// and the journal numbers its own items (turn:<turn>:<n>), while the backend's
// user row has the id the app gave it. So the comparison joins on units that
// both sides do carry: a user message (the client_message_id the app also uses
// as the saved row's id) and a turn (the turn id inside every id above).
// Assistant items are then only counted per turn, never matched one by one.

var turnItemID = regexp.MustCompile(`^turn:(.+):\d+$`)

type backendItem struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

// comparableKinds are the item kinds both sides spell the same way: backend kind
// -> journal item type. Errors, approvals, session and stop markers are left
// out because the app adds some of them on its own.
var comparableKinds = map[string]string{"text": "text", "thinking": "thinking", "tool": "tool_call"}

type result struct {
	conversation string
	backendItems int
	journalRows  int
	matched      int
	prefix       int
	onlyBackend  []string
	onlyJournal  []string
	open         []string
	orderDiff    int
	itemDiff     []string
	truncated    int
	gaps         int
	reset        string

	// Classes reported next to the differences. The backend does not store
	// approval cards (the app's toWire drops them) and its stop marker has a
	// random id, so these cannot be joined item by item: they are counted.
	approvals       int      // approval cards in the journal
	approvalPending int      // cards still pending in a finished turn
	errorDiff       []string // finished done/error turns whose error count differs
	errorUnclear    []string // same, but the turn was stopped, interrupted or timed out
	stopBackend     int      // stop markers in the backend
	stopJournal     int      // journal terminals that are stopped or interrupted, plus imported stop markers

	// How the current epoch began (its epoch row): "session_created",
	// "legacy_import", ... An import also reports how many records it holds and
	// whether it kept only the tail of the history.
	history         string
	importTip       int
	importDropped   int
	importTruncated bool
	originUnknown   bool // an annotation this build does not parse; it is not interpreted
}

// historyField is the " geçmiş=..." column: how the epoch began. Empty when the
// journal has no epoch row to report.
func (r *result) historyField() string {
	if r.history == "" {
		return ""
	}
	detail := ""
	switch {
	case r.originUnknown:
		detail = "(köken-bilinmiyor)"
	case r.history == chatjournal.EpochLegacyImport:
		detail = "(tip=" + strconv.Itoa(r.importTip)
		if r.importTruncated {
			detail += ",kesik-baş=" + strconv.Itoa(r.importDropped)
		}
		detail += ")"
	}
	return " geçmiş=" + r.history + detail
}

// legacyRecordID is the old stable id behind a "legacy:<id>" journal identity.
func legacyRecordID(itemID string) (string, bool) {
	return strings.CutPrefix(itemID, chatjournal.LegacyIDPrefix)
}

// diffs counts what should fail the check. A history prefix, an unfinished turn
// and a truncated row are reported but are not differences.
func (r *result) diffs() int {
	n := len(r.onlyBackend) + len(r.onlyJournal) + r.orderDiff + len(r.itemDiff) + len(r.errorDiff) + r.gaps
	if r.reset != "" {
		n++
	}
	return n
}

type journalItem struct {
	typ       string
	rev       int
	truncated bool
	status    string
}

// compare reads only ids, kinds and flags; no text is kept or returned.
func compare(conversation string, backend []backendItem, journal []chatjournal.Row) *result {
	r := &result{conversation: conversation, backendItems: len(backend), journalRows: len(journal)}

	var bUnits []string
	bSeen := map[string]bool{}
	bCount := map[string]int{}
	bErrors := map[string]int{}
	for _, it := range backend {
		if it.Kind == "stopped" {
			r.stopBackend++
		}
		switch it.Kind {
		case "user", "room_update":
			bUnits = append(bUnits, "u:"+it.ID)
			bSeen["u:"+it.ID] = true
		default:
			m := turnItemID.FindStringSubmatch(it.ID)
			if m == nil {
				continue
			}
			key := "t:" + m[1]
			if !bSeen[key] {
				bSeen[key] = true
				bUnits = append(bUnits, key)
			}
			if _, ok := comparableKinds[it.Kind]; ok {
				bCount[m[1]]++
			}
			if it.Kind == "error" {
				bErrors[m[1]]++
			}
		}
	}

	var jUnits []string
	jSeen := map[string]bool{}
	finished := map[string]bool{}
	reasons := map[string]string{}
	unitTurn := map[string]string{}
	items := map[string]map[string]journalItem{} // turn -> item id -> latest revision
	legacyTurns := map[string]bool{}
	for _, row := range journal {
		// Imported rows are joined by their legacy identity (the backend's own stable
		// id): user rows by that id even when it was not usable as a client_message_id,
		// item rows by the turn id inside it. Their turns are complete by construction
		// (nothing owns them), so they count as finished.
		legacyID, legacy := legacyRecordID(row.ItemID)
		if legacy && row.TurnID != "" {
			legacyTurns[row.TurnID] = true
			finished[row.TurnID] = true
			if _, ok := reasons[row.TurnID]; !ok {
				reasons[row.TurnID] = "legacy"
			}
		}
		switch row.Kind {
		case chatjournal.KindEpoch:
			if r.history == "" {
				r.history, r.importTip, r.importDropped, r.importTruncated, r.originUnknown = epochSummary(row.Data)
			}
		case chatjournal.KindGap:
			r.gaps++
		case chatjournal.KindTerminal:
			finished[row.TurnID] = true
			reason := flags(row.Data).Reason
			reasons[row.TurnID] = reason
			if reason == chatjournal.TermStopped || reason == chatjournal.TermInterrupted {
				r.stopJournal++
			}
		case chatjournal.KindUserMessage:
			key := "u:" + row.ClientMessageID
			switch {
			case legacy:
				key = "u:" + legacyID
			case row.ClientMessageID == "" && flags(row.Data).MidTurn && flags(row.Data).InputID != "":
				// A message given to the running turn (N41) carries no client
				// id; the backend stores it under the id the client gave it.
				key = "u:" + flags(row.Data).InputID
			case row.ClientMessageID == "":
				key = "u:#seq" + strconv.FormatInt(row.Seq, 10)
			}
			if !jSeen[key] {
				jSeen[key] = true
				jUnits = append(jUnits, key)
				unitTurn[key] = row.TurnID
			}
			if flags(row.Data).Truncated {
				r.truncated++
			}
			jTurn(row.TurnID, &jUnits, jSeen)
		case chatjournal.KindItem:
			jTurn(row.TurnID, &jUnits, jSeen)
			f := flags(row.Data)
			if legacy && f.Type == "stopped" {
				r.stopJournal++
			}
			if items[row.TurnID] == nil {
				items[row.TurnID] = map[string]journalItem{}
			}
			if prev, ok := items[row.TurnID][row.ItemID]; !ok || row.Revision >= prev.rev {
				items[row.TurnID][row.ItemID] = journalItem{typ: f.Type, rev: row.Revision, truncated: f.Truncated, status: f.Status}
			}
		}
	}
	for turn, byID := range items {
		for _, it := range byID {
			if it.truncated {
				r.truncated++
			}
			if it.typ == chatjournal.TypeApproval {
				r.approvals++
				if it.status == chatjournal.StatusPending && finished[turn] {
					r.approvalPending++
				}
			}
		}
	}

	// Backend units before the first one the journal also has predate it.
	r.prefix = -1
	for i, u := range bUnits {
		if jSeen[u] {
			r.prefix = i
			break
		}
	}
	if r.prefix < 0 {
		r.prefix = 0
		if len(jUnits) == 0 {
			r.prefix = len(bUnits)
		}
	}
	tail := bUnits[r.prefix:]

	var bCommon, jCommon []string
	inTail := map[string]bool{}
	for _, u := range tail {
		inTail[u] = true
		if jSeen[u] {
			r.matched++
			bCommon = append(bCommon, u)
		} else {
			r.onlyBackend = append(r.onlyBackend, u)
		}
	}
	openUnit := func(u string) bool {
		turn := u[2:]
		if u[0] == 'u' {
			turn = unitTurn[u]
		}
		return turn != "" && !finished[turn]
	}
	for _, u := range jUnits {
		switch {
		case inTail[u]:
			jCommon = append(jCommon, u)
		case openUnit(u):
			r.open = append(r.open, u)
		default:
			r.onlyJournal = append(r.onlyJournal, u)
		}
	}
	for i := range bCommon {
		if i >= len(jCommon) || bCommon[i] != jCommon[i] {
			r.orderDiff++
		}
	}

	for _, u := range bCommon {
		if u[0] != 't' || !finished[u[2:]] {
			continue
		}
		tid := u[2:]
		j := 0
		for _, it := range items[tid] {
			if it.typ == "text" || it.typ == "thinking" || it.typ == "tool_call" {
				j++
			}
		}
		jErrors := 0
		for _, it := range items[tid] {
			if it.typ == chatjournal.TypeError {
				jErrors++
			}
		}
		if bErrors[tid] != jErrors {
			entry := tid + " backend=" + strconv.Itoa(bErrors[tid]) + " defter=" + strconv.Itoa(jErrors)
			switch reasons[tid] {
			case chatjournal.TermDone, chatjournal.TermError, "legacy":
				r.errorDiff = append(r.errorDiff, entry)
			default:
				r.errorUnclear = append(r.errorUnclear, entry)
			}
		}
		if bCount[tid] != j {
			r.itemDiff = append(r.itemDiff, tid+" backend="+strconv.Itoa(bCount[tid])+" defter="+strconv.Itoa(j))
		}
	}
	return r
}

// epochSummary reads how an epoch began without keeping any text.
func epochSummary(data json.RawMessage) (reason string, tip, dropped int, truncated, unknown bool) {
	reason, origin, raw := chatjournal.ParseEpochData(data)
	if origin != nil {
		return reason, origin.Tip, origin.Dropped, origin.TruncatedHead, false
	}
	return reason, 0, 0, false, len(raw) > 0
}

// jTurn adds the turn a journal row belongs to as a unit on first sight.
func jTurn(turn string, units *[]string, seen map[string]bool) {
	if turn == "" || seen["t:"+turn] {
		return
	}
	seen["t:"+turn] = true
	*units = append(*units, "t:"+turn)
}

type rowFlags struct {
	Type      string `json:"type"`
	Truncated bool   `json:"truncated"`
	Status    string `json:"status"`
	Reason    string `json:"reason"`   // terminal rows
	MidTurn   bool   `json:"mid_turn"` // user rows
	InputID   string `json:"input_id"` // user rows
}

// flags decodes the two fields of a row's data the comparison needs.
func flags(data json.RawMessage) rowFlags {
	var f rowFlags
	if len(data) > 0 {
		_ = json.Unmarshal(data, &f)
	}
	return f
}
