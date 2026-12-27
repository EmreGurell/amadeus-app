package chatjournal

import (
	"encoding/json"
	"strconv"
	"unicode/utf8"
)

// Payload bounds. Inline bodies are capped so one runaway tool output cannot
// make a row, a page or a stream frame unbounded; the cut is marked, never
// silent.
const (
	MaxTextBytes      = 256 << 10 // assistant/thinking text snapshot
	MaxToolInputBytes = 8 << 10
	MaxOutputBytes    = 16 << 10 // inline tool output / error message head
	MaxUserBytes      = 64 << 10 // user message body
	MaxNoteBytes      = 1 << 10
	// A context breakdown is a few dozen small entries; this is its ceiling.
	MaxContextBreakdownBytes = 16 << 10
)

// Item statuses.
const (
	StatusRunning   = "running"
	StatusCompleted = "completed"
	StatusError     = "error"
	StatusCanceled  = "canceled"
	StatusPending   = "pending"
	StatusDecided   = "decided"
	StatusStale     = "stale"
)

// Item types.
const (
	TypeText     = "text"
	TypeThinking = "thinking"
	TypeToolCall = "tool_call"
	TypeApproval = "approval"
	TypeError    = "error"
	// TypeCompact marks where the provider compacted the conversation's context.
	TypeCompact = "compact"
)

// ItemData is the full snapshot carried by an item row; each revision repeats
// every field so the latest revision alone renders the item.
type ItemData struct {
	Type           string          `json:"type"`
	Status         string          `json:"status,omitempty"`
	Text           string          `json:"text,omitempty"`
	Tool           string          `json:"tool,omitempty"`
	CallID         string          `json:"call_id,omitempty"`
	Input          json.RawMessage `json:"input,omitempty"`
	Output         string          `json:"output,omitempty"`
	IsError        bool            `json:"is_error,omitempty"`
	Code           string          `json:"code,omitempty"`
	ApprovalID     string          `json:"approval_id,omitempty"`
	Decision       string          `json:"decision,omitempty"`
	Summary        string          `json:"summary,omitempty"`
	Risk           string          `json:"risk,omitempty"`
	Message        string          `json:"message,omitempty"`
	Brand          string          `json:"brand,omitempty"`
	RetryAt        string          `json:"retry_at,omitempty"`
	CLISessionID   string          `json:"cli_session_id,omitempty"`
	AttachmentID   string          `json:"attachment_id,omitempty"`
	AttachmentName string          `json:"attachment_name,omitempty"`
	AttachmentMIME string          `json:"attachment_mime,omitempty"`
	Note           string          `json:"note,omitempty"`
	Mode           string          `json:"mode,omitempty"`
	Signatures     []string        `json:"signatures,omitempty"`
	OnceOnly       *bool           `json:"once_only,omitempty"`
	Truncated      bool            `json:"truncated,omitempty"`
	// Cost and usage of a legacy "done" item (live turns carry these on the terminal row).
	CostUSD      *float64 `json:"cost_usd,omitempty"`
	InputTokens  int      `json:"input_tokens,omitempty"`
	OutputTokens int      `json:"output_tokens,omitempty"`
	// Context fullness of a legacy "done" item (live turns carry it on the terminal row).
	ContextTokens    int             `json:"context_tokens,omitempty"`
	ContextWindow    int             `json:"context_window,omitempty"`
	ContextBreakdown json.RawMessage `json:"context_breakdown,omitempty"`
	// Compaction details of a compact item, each only when the provider reported it.
	CompactTrigger string `json:"compact_trigger,omitempty"`
	PreTokens      int    `json:"pre_tokens,omitempty"`
	PostTokens     int    `json:"post_tokens,omitempty"`
	// A usage limit error's fields (L1, router.StreamEvent's): with Code,
	// Brand and RetryAt above they let a reloaded chat draw the same card.
	ErrorClass  string `json:"error_class,omitempty"`
	RetrySource string `json:"retry_source,omitempty"`
	LimitWindow string `json:"limit_window,omitempty"`
	Account     string `json:"account,omitempty"`
	HasFallback *bool  `json:"has_fallback,omitempty"`
	// A notice to the person (H7.3a, NotifyUser), kept as a notice line item
	// (type fast_warning) so an older reader shows its message: the notice's
	// own id (set only on such an item), its optional title and when it was
	// sent (RFC 3339); its message is Text.
	NoticeID string `json:"notice_id,omitempty"`
	Title    string `json:"title,omitempty"`
	At       string `json:"at,omitempty"`
	// Files handed to the person (H7.3c-1, SendFileToUser), kept as a notice
	// line item too: the delivery's own id (set only on such an item), its
	// files and its optional caption; At is when they were sent, Text the line
	// an older reader shows.
	FileID  string     `json:"file_id,omitempty"`
	Files   []ItemFile `json:"files,omitempty"`
	Caption string     `json:"caption,omitempty"`
	// A page shown to the person (H7.3d-1, Artifact), kept as a notice line
	// item too: the artifact's id (set only on such an item), the version and
	// its size in bytes, and the publication's own id; AttachmentID is the
	// stored page, Title its title, At when it was published, Text the line an
	// older reader shows.
	ArtifactID string `json:"artifact_id,omitempty"`
	Version    int    `json:"version,omitempty"`
	Size       int64  `json:"size,omitempty"`
	PublishID  string `json:"publish_id,omitempty"`
}

// ItemFile is one file of a SendFileToUser item: a stored attachment.
type ItemFile struct {
	AttachmentID string `json:"attachment_id"`
	Name         string `json:"name"`
	MIME         string `json:"mime"`
	Size         int64  `json:"size"`
}

// UserMessageData is the body of a user_message row.
type UserMessageData struct {
	Text      string   `json:"text"`
	SkillIDs  []string `json:"skill_ids,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
	// AttachmentIDs and RoomDeliveredSeq echo what the request already carried.
	AttachmentIDs    []string `json:"attachment_ids,omitempty"`
	RoomDeliveredSeq int      `json:"room_delivered_seq,omitempty"`
	// MidTurn marks a message given to a turn while it ran (N41): it belongs
	// to that turn, after what the turn streamed before the model read it,
	// and opens no turn of its own. InputID is the id the client gave it.
	// Such a row carries no client_message_id: a repeated one would mute the
	// rest of the turn (the writer's duplicate rule is for a turn's opener).
	MidTurn bool   `json:"mid_turn,omitempty"`
	InputID string `json:"input_id,omitempty"`
	// Input is the message's marker object, in the shape the desktop keeps on
	// its own transcript item: {"auto_resume":"continue"} on the message the
	// gateway sent itself to resume a chat after a usage limit (VPS-1b). Set
	// only by the gateway, never from a request.
	Input json.RawMessage `json:"input,omitempty"`
}

// TerminalData is the body of a terminal row.
type TerminalData struct {
	Reason       string   `json:"reason"`
	Message      string   `json:"message,omitempty"`
	InputTokens  int      `json:"input_tokens,omitempty"`
	OutputTokens int      `json:"output_tokens,omitempty"`
	CostUSD      *float64 `json:"cost_usd,omitempty"`
	Truncated    bool     `json:"truncated,omitempty"`
	// From the done event, when it carried them.
	CLISessionID           string `json:"cli_session_id,omitempty"`
	FastModeState          string `json:"fast_mode_state,omitempty"`
	FastModeDisabledReason string `json:"fast_mode_disabled_reason,omitempty"`
	ContextTokens          int    `json:"context_tokens,omitempty"`
	ContextWindow          int    `json:"context_window,omitempty"`
	// ContextBreakdown is done's context_breakdown object as the stream sent
	// it (router.ContextBreakdown). Kept raw: readers pass it on and must not
	// fail on fields they do not know.
	ContextBreakdown json.RawMessage `json:"context_breakdown,omitempty"`
}

// Bound cuts s to at most max bytes on a rune boundary and reports whether it cut.
func Bound(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// BoundJSON keeps raw when it fits; otherwise it returns a small valid JSON
// object that says how much was dropped, so the row stays decodable.
func BoundJSON(raw json.RawMessage, max int) (json.RawMessage, bool) {
	if len(raw) <= max {
		return raw, false
	}
	return json.RawMessage(`{"truncated":true,"bytes":` + strconv.Itoa(len(raw)) + `}`), true
}
