// Package receipt writes an append-only JSONL audit trail of every routing
// decision the gateway makes - the "makbuz" (receipt) layer from the Amadeus
// spec. Amadeus#12 added a minimal reader (Writer.TodaySummary) for the
// dashboard's cost display; anything beyond a same-day cost/count rollup is
// still meant to be read with grep/jq.
package receipt

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"amadeus/internal/redact"
)

// Result classifies the outcome of a routing attempt.
type Result string

const (
	ResultSuccess     Result = "success"
	ResultRateLimited Result = "rate_limited"
	ResultError       Result = "error"
	// ResultCanceled is a native turn that stopped because its context was
	// canceled after it had already spent tokens: the user pressed stop, or
	// the client went away while the turn waited for an approval (it is then
	// continued by a Resume, which writes its own line). Not an account
	// failure, so it is kept apart from ResultError; the line exists because
	// the tokens were billed.
	ResultCanceled Result = "canceled"
	// ResultToolCall is one tool execution inside a native-engine turn
	// (Amadeus#20), not a routing attempt. Kept in the same file so a day's
	// activity reads in one place, but deliberately excluded from the cost and
	// attempt rollups below - a turn's tokens are already accounted for on its
	// own success line, and counting tool lines as attempts would inflate the
	// dashboard's "bugünkü çağrı" figure several-fold.
	ResultToolCall Result = "tool_call"
)

// Receipt is one JSONL record: one attempt to route a request through one
// account. InputTokens/OutputTokens/CostUSD are omitempty - older receipts
// (written before Amadeus#5) and brands that don't report cost (codex)
// decode/encode fine without them.
type Receipt struct {
	Timestamp    time.Time `json:"timestamp"`
	AccountID    string    `json:"account_id"`
	Brand        string    `json:"brand"`
	Model        string    `json:"model,omitempty"`
	Result       Result    `json:"result"`
	ExitCode     int       `json:"exit_code"`
	ErrorMessage string    `json:"error_message,omitempty"`
	DurationMs   int64     `json:"duration_ms"`
	InputTokens  int       `json:"input_tokens,omitempty"`
	OutputTokens int       `json:"output_tokens,omitempty"`
	// CacheReadInputTokens/CacheCreationInputTokens are prompt-cache counters,
	// reported beside InputTokens (which is then the uncached part only).
	// Written by the native loop's turn line (H2.2a); 0 and omitted elsewhere.
	CacheReadInputTokens     int      `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int      `json:"cache_creation_input_tokens,omitempty"`
	CostUSD                  *float64 `json:"cost_usd,omitempty"`

	// Tool-level fields (Amadeus#20), set only on ResultToolCall lines. Until
	// now a receipt recorded that a call happened and what it cost, but never
	// what the agent actually DID - which file it wrote, which command it ran.
	// These close that gap. Token/cost fields stay empty here on purpose; see
	// ResultToolCall's note.
	ToolName     string `json:"tool_name,omitempty"`
	ToolInput    string `json:"tool_input,omitempty"` // truncated, see toolInputLimit
	ToolDecision string `json:"tool_decision,omitempty"`
	ToolIsError  bool   `json:"tool_is_error,omitempty"`
	// ToolVia is the proxy the model called ToolName through (H2.9d: CallTool
	// for a deferred external tool); ToolName and ToolInput are then the
	// target's own. Empty for a direct call.
	ToolVia   string `json:"tool_via,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	AgentID   string `json:"agent_id,omitempty"`

	// Link fields (H6.1e), appended after the older ones and omitted when empty,
	// so old lines and old readers are unaffected. They come from the gateway's
	// own ids (see Link), never from the model or the client.
	RoomID          string `json:"room_id,omitempty"`
	ParentSessionID string `json:"parent_session_id,omitempty"`
	Origin          string `json:"origin,omitempty"`
}

// Origin values of Receipt.Origin. Empty is an ordinary line.
const (
	// OriginSubagent marks a turn (or tool call) of a sub-agent in a room.
	OriginSubagent = "subagent"
	// OriginSubagentWake marks the main chat's own turn that the gateway
	// started because a sub-agent's result was ready.
	OriginSubagentWake = "subagent_wake"
	// OriginResultReminder marks the sub-agent's "finish with ReturnResult"
	// reminder turn.
	OriginResultReminder = "result_reminder"
)

// Link ties a receipt line to the room and the main chat it belongs to. The
// zero Link adds nothing, which keeps every ordinary line byte-identical.
type Link struct {
	RoomID string
	// ParentSessionID is the session of the main chat that opened the room;
	// set only for rooms opened from a chat.
	ParentSessionID string
	Origin          string
}

// IsZero reports a Link that adds nothing.
func (l Link) IsZero() bool { return l == Link{} }

// Apply copies the link onto r.
func (l Link) Apply(r *Receipt) {
	if l.IsZero() {
		return
	}
	r.RoomID, r.ParentSessionID, r.Origin = l.RoomID, l.ParentSessionID, l.Origin
}

// TodayAttemptsLimit bounds the number of attempt rows exposed by the
// receipt detail endpoint.
const TodayAttemptsLimit = 2000

// Attempt is the intentionally limited public view of one routing attempt.
// CostUSD stays present as null when the CLI did not report a cost.
type Attempt struct {
	Timestamp    time.Time `json:"timestamp"`
	AccountID    string    `json:"account_id"`
	Brand        string    `json:"brand"`
	Model        string    `json:"model"`
	Result       Result    `json:"result"`
	InputTokens  int       `json:"input_tokens"`
	OutputTokens int       `json:"output_tokens"`
	CostUSD      *float64  `json:"cost_usd"`
}

// toolInputLimit caps the recorded arguments. A receipt is an audit trail, not
// a copy of every file the agent wrote: a full Write payload would make
// the day's file unreadable and could persist content the user never meant to
// keep on disk twice.
const toolInputLimit = 2000

// TruncateToolInput caps s at toolInputLimit, marking what was cut.
func TruncateToolInput(s string) string {
	if len(s) <= toolInputLimit {
		return s
	}
	return s[:toolInputLimit] + fmt.Sprintf("… (+%d karakter)", len(s)-toolInputLimit)
}

// Writer appends receipts to a daily-rotated JSONL file under dir
// (receipts-YYYY-MM-DD.jsonl, per the date of each receipt's Timestamp).
type Writer struct {
	dir string
	mu  sync.Mutex
	// usage caches the per-room sums of RoomUsage.
	usage usageCache
}

// NewWriter returns a Writer that creates dir if needed on first Write.
func NewWriter(dir string) *Writer {
	w := &Writer{dir: dir}
	w.usage.maxRooms = defaultUsageRooms
	return w
}

// Write appends r as one JSON line to the day's receipt file. If r.Timestamp
// is zero, time.Now() is used.
//
// ErrorMessage and ToolInput are masked here, not just at their callers'
// sites (internal/router already masks CLI stderr before setting
// ErrorMessage): this is the one place every receipt line passes through, so
// it is the backstop that catches a credential-shaped value regardless of
// which caller produced it - including the native harness's ToolInput, which
// had no masking of its own before TASKS.md item 7.
func (w *Writer) Write(r Receipt) error {
	if r.Timestamp.IsZero() {
		r.Timestamp = time.Now()
	}
	r.ErrorMessage = redact.Text(r.ErrorMessage)
	r.ToolInput = redact.Text(r.ToolInput)

	w.mu.Lock()
	defer w.mu.Unlock()

	if err := os.MkdirAll(w.dir, 0o755); err != nil {
		return fmt.Errorf("receipt: mkdir %s: %w", w.dir, err)
	}

	name := fmt.Sprintf("receipts-%s.jsonl", r.Timestamp.Format("2006-01-02"))
	path := filepath.Join(w.dir, name)

	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("receipt: open %s: %w", path, err)
	}
	defer f.Close()

	line, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("receipt: marshal: %w", err)
	}

	if _, err := f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("receipt: write %s: %w", path, err)
	}

	return nil
}

// Summary is a same-day rollup of receipts - the dashboard's "Bugünkü
// maliyet" briefing cell (Amadeus#12).
type Summary struct {
	Date         string  `json:"date"`
	TotalCostUSD float64 `json:"total_cost_usd"`
	AttemptCount int     `json:"attempt_count"`
	// ToolCallCount is reported separately (Amadeus#20) rather than folded
	// into AttemptCount: a single turn can run a dozen tools, and mixing them
	// would make "how many calls did I make today" meaningless.
	ToolCallCount int `json:"tool_call_count"`
}

// TodaySummary reads today's receipt file (server-local date, the same
// source Write uses for its own rotation) and sums CostUSD across every
// line, skipping any that don't have one (nil, or a brand that doesn't
// report cost) and any malformed line (defensive - a hand-edited or
// truncated file shouldn't break the dashboard's cost display). A missing
// file (no requests yet today) is not an error - it returns a zero-value
// Summary for today's date.
func (w *Writer) TodaySummary() (Summary, error) {
	summary := Summary{}
	date, err := w.forEachToday(func(r Receipt) {
		if r.Result == ResultToolCall {
			summary.ToolCallCount++
			return
		}
		summary.AttemptCount++
		if r.CostUSD != nil {
			summary.TotalCostUSD += *r.CostUSD
		}
	})
	if err != nil {
		return Summary{}, err
	}
	summary.Date = date
	return summary, nil
}

// TodayAttempts returns today's non-tool-call receipt rows, ordered by time.
// When the daily file exceeds TodayAttemptsLimit, it keeps the latest rows
// and reports that earlier rows were truncated.
func (w *Writer) TodayAttempts() (attempts []Attempt, truncated bool, err error) {
	attempts = make([]Attempt, 0)
	_, err = w.forEachToday(func(r Receipt) {
		if r.Result == ResultToolCall {
			return
		}
		attempts = append(attempts, Attempt{
			Timestamp:    r.Timestamp,
			AccountID:    r.AccountID,
			Brand:        r.Brand,
			Model:        r.Model,
			Result:       r.Result,
			InputTokens:  r.InputTokens,
			OutputTokens: r.OutputTokens,
			CostUSD:      r.CostUSD,
		})
	})
	if err != nil {
		return nil, false, err
	}
	sort.SliceStable(attempts, func(i, j int) bool {
		return attempts[i].Timestamp.Before(attempts[j].Timestamp)
	})
	if len(attempts) > TodayAttemptsLimit {
		truncated = true
		attempts = attempts[len(attempts)-TodayAttemptsLimit:]
	}
	return attempts, truncated, nil
}

// AccountDay is one account's same-day observed usage from the receipt file
// (Amadeus#27 1c). CostUSD is nil when no attempt reported a cost - callers
// must not treat a missing cost as $0 (the usage screen's own rule).
// CostComplete is true only when every attempt had a CostUSD (vacuously true
// for zero attempts).
type AccountDay struct {
	AccountID     string     `json:"account_id"`
	Brand         string     `json:"brand"`
	AttemptCount  int        `json:"attempt_count"`
	InputTokens   int        `json:"input_tokens"`
	OutputTokens  int        `json:"output_tokens"`
	CostUSD       *float64   `json:"cost_usd,omitempty"`
	CostComplete  bool       `json:"cost_complete"`
	LastAttemptAt *time.Time `json:"last_attempt_at,omitempty"`
}

// TodayByAccount groups today's non-tool-call receipts by AccountID, in first-
// seen order. A missing file is not an error - empty map, today's date.
func (w *Writer) TodayByAccount() (date string, accounts []AccountDay, err error) {
	index := map[string]int{}
	date, err = w.forEachToday(func(r Receipt) {
		if r.Result == ResultToolCall || r.AccountID == "" {
			return
		}
		i, ok := index[r.AccountID]
		if !ok {
			accounts = append(accounts, AccountDay{AccountID: r.AccountID, Brand: r.Brand, CostComplete: true})
			i = len(accounts) - 1
			index[r.AccountID] = i
		}
		row := &accounts[i]
		if row.Brand == "" && r.Brand != "" {
			row.Brand = r.Brand
		}
		row.AttemptCount++
		row.InputTokens += r.InputTokens
		row.OutputTokens += r.OutputTokens
		if r.CostUSD != nil {
			if row.CostUSD == nil {
				v := *r.CostUSD
				row.CostUSD = &v
			} else {
				*row.CostUSD += *r.CostUSD
			}
		} else {
			row.CostComplete = false
		}
		ts := r.Timestamp
		if row.LastAttemptAt == nil || ts.After(*row.LastAttemptAt) {
			row.LastAttemptAt = &ts
		}
	})
	return date, accounts, err
}

func (w *Writer) forEachToday(fn func(Receipt)) (string, error) {
	today := time.Now().Format("2006-01-02")
	path := filepath.Join(w.dir, fmt.Sprintf("receipts-%s.jsonl", today))
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return today, nil
	}
	if err != nil {
		return "", fmt.Errorf("receipt: open %s: %w", path, err)
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r Receipt
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			continue
		}
		fn(r)
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("receipt: scan %s: %w", path, err)
	}
	return today, nil
}
