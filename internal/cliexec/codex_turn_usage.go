package cliexec

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
)

// codex exec --json's turn.completed.usage is the thread's running total
// (total_token_usage), not the turn's: `exec resume` restores the total from
// the rollout and keeps adding to it (confirmed live, codex-cli 0.160.1: a
// resumed one-line turn reported input 30153 = the rollout's earlier total
// 15294 + this turn's 14859). A turn's own numbers are therefore the reported
// total minus the thread's total before the process started, which the
// gateway reads from the same rollout file before launching codex.

// codexTokenTotals is a thread's running total_token_usage.
type codexTokenTotals struct {
	Input, Output int
}

// codexUsageBase is what a codex turn's reported totals are measured from.
// Resumed false: a new thread, whose totals are this turn's alone. Known false
// on a resumed thread: its earlier total could not be read, so the turn's own
// numbers are unknown.
type codexUsageBase struct {
	Resumed bool
	Known   bool
	Totals  codexTokenTotals
}

// turnTokens converts turn.completed's running totals to this turn's share.
// Unknown reads as zero (the receipt's "not reported"), never the inflated
// total. A total below the base means codex did not carry the earlier turns
// forward this time, so the reported numbers are already the turn's own.
func (b codexUsageBase) turnTokens(input, output int) (int, int) {
	if !b.Resumed {
		return input, output
	}
	if !b.Known {
		return 0, 0
	}
	if input < b.Totals.Input || output < b.Totals.Output {
		return input, output
	}
	return input - b.Totals.Input, output - b.Totals.Output
}

// readCodexUsageBase reads the base for a turn about to resume threadID.
func readCodexUsageBase(codexHome, threadID string) codexUsageBase {
	totals, ok := codexThreadTotals(codexHome, threadID)
	return codexUsageBase{Resumed: true, Known: ok, Totals: totals}
}

type codexTotalTokenCountLine struct {
	Type    string `json:"type"`
	Payload struct {
		Type string `json:"type"`
		Info *struct {
			Total *struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"total_token_usage"`
		} `json:"info"`
	} `json:"payload"`
}

// codexThreadTotals is the newest total_token_usage in threadID's rollout. A
// rollout without any (no model call finished yet) is a zero total, unless it
// is a branch (codex_fork.go): its totals start from its parent's at the fork
// point, which codex carries into the branch's first turn (seen live, 0.160.1:
// a branch's first turn reported the parent's total plus its own), so that is
// read from the parent's rollout up to where the branch's history ends. A
// missing or unreadable rollout, the branch's or a parent's, is not ok.
func codexThreadTotals(codexHome, threadID string) (codexTokenTotals, bool) {
	path, err := findCodexRollout(codexHome, threadID)
	if err != nil || path == "" {
		return codexTokenTotals{}, false
	}
	// A branch of a branch reads through each; the bound only stops a
	// rollout that (wrongly) names itself or a cycle.
	end := int64(-1)
	for depth := 0; depth < codexMaxForkDepth; depth++ {
		totals, found, base, ok := codexRolloutTotals(path, end)
		if !ok {
			return codexTokenTotals{}, false
		}
		if found || base == nil {
			return totals, true
		}
		path, err = findCodexRollout(codexHome, base.ThreadID)
		if err != nil || path == "" {
			return codexTokenTotals{}, false
		}
		end = base.EndByteOffset
	}
	return codexTokenTotals{}, false
}

const codexMaxForkDepth = 16

// codexHistoryBase is a branch rollout's pointer into its parent's: the
// branch's history is the parent rollout's first EndByteOffset bytes
// (session_meta.history_base, codex 0.160).
type codexHistoryBase struct {
	ThreadID      string `json:"thread_id"`
	EndByteOffset int64  `json:"end_byte_offset"`
}

// codexRolloutTotals is the newest total_token_usage in the rollout at path
// within its first end bytes (all of it when end < 0). found false with ok:
// there is none; base is then the rollout's history_base, nil when it is not
// a branch. The tail is tried first; a tail without a usable record (one huge
// later line) falls back to reading the whole range.
func codexRolloutTotals(path string, end int64) (totals codexTokenTotals, found bool, base *codexHistoryBase, ok bool) {
	file, err := os.Open(path)
	if err != nil {
		return totals, false, nil, false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return totals, false, nil, false
	}
	size := info.Size()
	if end >= 0 {
		if end > size {
			return totals, false, nil, false // not the history the branch was cut from
		}
		size = end
	}
	offset := max(size-codexContextTailBytes, 0)
	data, err := io.ReadAll(io.NewSectionReader(file, offset, size-offset))
	if err != nil {
		return totals, false, nil, false
	}
	lines := bytes.Split(data, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if offset > 0 && i == 0 {
			break // the first line of a tail read may be cut
		}
		if totals, ok := codexTotalsFromLine(lines[i]); ok {
			return totals, true, nil, true
		}
	}
	if offset > 0 {
		var newest codexTokenTotals
		reader := bufio.NewReader(io.NewSectionReader(file, 0, size))
		for {
			line, err := reader.ReadBytes('\n')
			if totals, ok := codexTotalsFromLine(line); ok {
				newest, found = totals, true
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return codexTokenTotals{}, false, nil, false
			}
		}
		if found {
			return newest, true, nil, true
		}
	}
	return codexTokenTotals{}, false, codexRolloutHistoryBase(file), true
}

// codexRolloutHistoryBase reads the rollout's first line, its session_meta,
// for history_base. The line holds the base instructions, so it can be large;
// a rollout whose first line cannot be read is taken as not a branch.
func codexRolloutHistoryBase(file *os.File) *codexHistoryBase {
	line, _ := bufio.NewReader(io.NewSectionReader(file, 0, streamMaxScanLine)).ReadBytes('\n')
	if !bytes.Contains(line, []byte(`"history_base"`)) {
		return nil
	}
	var meta struct {
		Type    string `json:"type"`
		Payload struct {
			HistoryBase *codexHistoryBase `json:"history_base"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &meta) != nil || meta.Type != "session_meta" || meta.Payload.HistoryBase == nil ||
		meta.Payload.HistoryBase.ThreadID == "" || meta.Payload.HistoryBase.EndByteOffset <= 0 {
		return nil
	}
	return meta.Payload.HistoryBase
}

func codexTotalsFromLine(line []byte) (codexTokenTotals, bool) {
	if !bytes.Contains(line, []byte(`"total_token_usage"`)) {
		return codexTokenTotals{}, false
	}
	var entry codexTotalTokenCountLine
	if json.Unmarshal(line, &entry) != nil || entry.Type != "event_msg" || entry.Payload.Type != "token_count" ||
		entry.Payload.Info == nil || entry.Payload.Info.Total == nil {
		return codexTokenTotals{}, false
	}
	total := entry.Payload.Info.Total
	return codexTokenTotals{Input: total.InputTokens, Output: total.OutputTokens}, true
}
