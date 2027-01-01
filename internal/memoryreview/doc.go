// Package memoryreview is H4.2a: once a main chat has gone quiet after enough
// new messages, a small model is shown the tail of the conversation and
// proposes at most three small changes to the memory files; this code checks
// every proposal, applies the ones that hold, writes each to its own log, and
// lets the person undo them one by one.
//
// The package knows neither HTTP nor chats. What it needs from the gateway
// comes through Backend (the conversation text, the model call, the account
// and memory policy as they are right now) and Memory (the store); the clock
// is injected. Everything it keeps is under one private directory:
//
//	setting.json  the person's switch (absent: on; unreadable: off)
//	state.json    per chat: counters and ids, never any text
//	changes.json  the newest 200 changes, each with the line it replaced
//	tasks.json    work the person asked for repeatedly (tasks.go)
//	merge.json    when each file was last tidied (consolidate.go), no text
//
// Why the checks live here and not in the prompt: the model reads a
// conversation that may hold text from the web or from tools, and what it
// writes is injected into every later session. A change is applied only when
// it quotes, word for word, something the PERSON wrote in this very input;
// text the bot or a tool produced can never be the evidence.
package memoryreview

import (
	"errors"
	"time"
)

// The numbers of the design (.context/h4-2-rea.md, the H4.2a brief).
const (
	// Threshold is how many new person messages a chat needs before a review.
	Threshold = 10
	// Silence is how long a chat must have had no turn.
	Silence = 3 * time.Minute
	// RetryAfter is the wait after a transient failure or a limit.
	RetryAfter = time.Hour
	// BusyRetry is the wait of a chat whose review found another one running.
	BusyRetry = 30 * time.Second
	// MaxFailures is how many failures in a row drop the batch.
	MaxFailures = 3
	// DailyCap is the most model calls in 24 hours, in all chats: a review is
	// one, the tidying that may come before it another.
	DailyCap = 20
	// MaxChats bounds state.json; the chat quiet the longest goes first.
	MaxChats = 500
	// MaxPersonTurns bounds the turn ids kept per chat.
	MaxPersonTurns = 200
	// MaxRecords bounds changes.json.
	MaxRecords = 200

	// MaxEdits and MaxRemoves bound one review.
	MaxEdits   = 3
	MaxRemoves = 1

	// ModelTimeout and ModelOutputTokens bound the model call.
	ModelTimeout      = 120 * time.Second
	ModelOutputTokens = 1024
	// ReasoningOutputTokens is the output bound of a model whose reasoning
	// counts toward it (Codex); the answer itself is bound by MaxResponseBytes.
	ReasoningOutputTokens = 4096
	// MaxResponseBytes is the most of an answer that is read.
	MaxResponseBytes = 8 << 10

	// MaxMessageRunes and MaxInputRunes bound the conversation text.
	MaxMessageRunes = 2000
	MaxInputRunes   = 24000

	// LimitPercent: a usage window past this share (and not yet reset) skips
	// the review.
	LimitPercent = 75

	// MinTextRunes, MaxTextRunes and MinEvidenceRunes bound a proposal.
	MinTextRunes     = 10
	MaxTextRunes     = 300
	MinEvidenceRunes = 12
)

// Result is how the last review ended, as the person is told.
type Result string

const (
	ResultOK       Result = "ok"
	ResultEmpty    Result = "empty"
	ResultLimit    Result = "limit"
	ResultError    Result = "error"
	ResultNoSource Result = "no_source"
)

// Kind is where a chat's text is read from.
type Kind string

const (
	// KindNative: a native chat, its conversation store.
	KindNative Kind = "native"
	// KindBridge: a Claude or Codex chat on the approval bridge, the chat journal.
	KindBridge Kind = "bridge"
)

// Job names a chat and what a review of it needs to find again. Ids only.
type Job struct {
	ChatID string `json:"chat_id"`
	Kind   Kind   `json:"kind"`
	// ConversationID is the journal session of a bridge chat.
	ConversationID string `json:"conversation_id,omitempty"`
	// AgentID is the memory agent id: the chat's agent, or "brand:<brand>".
	AgentID   string `json:"agent_id,omitempty"`
	ProjectID int    `json:"project_id,omitempty"`
	AccountID string `json:"account_id,omitempty"`
	Brand     string `json:"brand,omitempty"`
	Model     string `json:"model,omitempty"`
}

// Message is one plain-text message of a conversation. Role is "user" (the
// person wrote it) or "assistant" (the bot said it).
type Message struct {
	Role string
	Text string
}

// Roles of a Message.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
)

var (
	// ErrSkip: nothing is to be done for this chat (an isolated or read-only
	// memory, an account that is gone or not a kind this runs on).
	ErrSkip = errors.New("memoryreview: skipped")
	// ErrLimit: the account's usage is high or it is cooling down, or the
	// model call hit a usage limit. Not a failure.
	ErrLimit = errors.New("memoryreview: usage limit")
	// ErrNoSource: the conversation text cannot be read.
	ErrNoSource = errors.New("memoryreview: no source")
	// ErrNotFound: no such change.
	ErrNotFound = errors.New("memoryreview: change not found")
	// ErrChanged: the file no longer holds the line the change wrote.
	ErrChanged = errors.New("Bu kayıt sonradan değişmiş; geri alınamadı.")
	// ErrFull: undoing would not fit the file's budget.
	ErrFull = errors.New("Bellek dolu; geri alınamadı. Önce yer aç.")
)
