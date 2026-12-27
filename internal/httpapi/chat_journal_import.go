package httpapi

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"regexp"
	"time"

	"amadeus/internal/chatjournal"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// importSourceVersion is the only body schema this gateway accepts.
const importSourceVersion = 1

// maxImportBodyBytes bounds a request body. The journal keeps at most
// chatjournal.DefaultImportMaxBytes of it (the tail); the rest is rejected up
// front so a runaway client cannot make the gateway buffer an unbounded body.
const maxImportBodyBytes = 16 << 20

var (
	importSourcePattern = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,63}$`)
	legacyTurnPattern   = regexp.MustCompile(`^turn:(.+):\d+$`)
)

// importWireItem is one stored message exactly as the desktop app's wire format
// has it (packages/chat-core WireItem). The mapping to journal shapes is done
// here, so the client sends what it already has.
type importWireItem struct {
	ID           string          `json:"id"`
	Kind         string          `json:"kind"`
	Text         *string         `json:"text"`
	Tool         *string         `json:"tool"`
	Input        json.RawMessage `json:"input"`
	Output       *string         `json:"output"`
	IsError      *bool           `json:"is_error"`
	CostUSD      *float64        `json:"cost_usd"`
	InputTokens  *int            `json:"input_tokens"`
	OutputTokens *int            `json:"output_tokens"`
	Attachments  []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		MIME string `json:"mime"`
		Size int64  `json:"size"`
	} `json:"attachments"`
}

type importRequest struct {
	Source        string           `json:"source"`
	SourceVersion int              `json:"source_version"`
	SourceTip     json.RawMessage  `json:"source_tip"`
	Items         []importWireItem `json:"items"`
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func validLegacyID(id string) bool {
	if id == "" || len(id) > 256 {
		return false
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// wireItemFields are the numbers chat-core keeps in a done or compact item's
// input (the stored message has no columns of its own for them). Anything
// unreadable is zero, which the callers treat as not reported.
type wireItemFields struct {
	ContextTokens  int    `json:"context_tokens"`
	ContextWindow  int    `json:"context_window"`
	CompactTrigger string `json:"compact_trigger"`
	PreTokens      int    `json:"pre_tokens"`
	PostTokens     int    `json:"post_tokens"`
	// ContextBreakdown is passed on as stored; only its outer shape is checked.
	ContextBreakdown json.RawMessage `json:"context_breakdown"`
}

// wireMidTurn says whether a stored user item is a mid-turn message: chat-core
// keeps the mark in its input ({"mid_turn": true}), like forkAnchor.
func wireMidTurn(raw json.RawMessage) bool {
	var f struct {
		MidTurn bool `json:"mid_turn"`
	}
	return json.Unmarshal(raw, &f) == nil && f.MidTurn
}

// attachMidTurnRows gives each imported mid-turn row the turn id of the turn it
// was given to, as the live writer does: the nearest record of the same turn
// (between the opener before it and the next opener) that names a turn,
// preferring the ones before it. Without one the row keeps no turn id, like the
// imported opener.
func attachMidTurnRows(recs []chatjournal.LegacyRecord) {
	opener := func(r chatjournal.LegacyRecord) bool {
		d, ok := r.Data.(chatjournal.UserMessageData)
		return r.Kind == chatjournal.KindUserMessage && !(ok && d.MidTurn)
	}
	for i := range recs {
		if d, ok := recs[i].Data.(chatjournal.UserMessageData); !ok || !d.MidTurn || recs[i].TurnID != "" {
			continue
		}
		for j := i - 1; j >= 0 && !opener(recs[j]) && recs[i].TurnID == ""; j-- {
			recs[i].TurnID = recs[j].TurnID
		}
		for j := i + 1; j < len(recs) && !opener(recs[j]) && recs[i].TurnID == ""; j++ {
			recs[i].TurnID = recs[j].TurnID
		}
	}
}

func wireItemInput(raw json.RawMessage) wireItemFields {
	var f wireItemFields
	if json.Unmarshal(raw, &f) != nil {
		return wireItemFields{}
	}
	if f.CompactTrigger != "manual" && f.CompactTrigger != "auto" {
		f.CompactTrigger = ""
	}
	return f
}

// legacyRecord maps a wire item to a journal record. ok is false for kinds the
// journal does not hold (approval cards and waiting markers are live state, not
// history).
func legacyRecord(it importWireItem) (rec chatjournal.LegacyRecord, ok bool) {
	rec = chatjournal.LegacyRecord{ID: it.ID}
	if m := legacyTurnPattern.FindStringSubmatch(it.ID); m != nil && len(m[1]) <= 256 {
		rec.TurnID = m[1]
	}
	text, cut := chatjournal.Bound(str(it.Text), chatjournal.MaxTextBytes)
	switch it.Kind {
	case "user", "room_update":
		body, userCut := chatjournal.Bound(str(it.Text), chatjournal.MaxUserBytes)
		var ids []string
		for _, a := range it.Attachments {
			ids = append(ids, a.ID)
		}
		rec.Kind = chatjournal.KindUserMessage
		data := chatjournal.UserMessageData{Text: body, Truncated: userCut, AttachmentIDs: boundIDs(ids)}
		switch {
		case it.Kind == "user" && wireMidTurn(it.Input):
			// A message given to a running turn (N41) is stored the way the live
			// writer stores it: no client_message_id (a repeated one would mute the
			// rest of the turn, and the id never opened a turn), the id as input_id.
			// The handler gives it the turn of the records around it.
			data.MidTurn = true
			if journalIDPattern.MatchString(it.ID) {
				data.InputID = it.ID
			}
		case it.Kind == "user" && journalIDPattern.MatchString(it.ID):
			rec.ClientMessageID = it.ID
		}
		rec.Data = data
		return rec, true
	case "text", "thinking":
		rec.Kind = chatjournal.KindItem
		rec.Data = chatjournal.ItemData{Type: it.Kind, Status: chatjournal.StatusCompleted, Text: text, Truncated: cut}
		return rec, true
	case "tool":
		in := it.Input
		if string(in) == "null" {
			in = nil
		}
		in, inCut := chatjournal.BoundJSON(in, chatjournal.MaxToolInputBytes)
		out, outCut := chatjournal.Bound(str(it.Output), chatjournal.MaxOutputBytes)
		d := chatjournal.ItemData{Type: chatjournal.TypeToolCall, Tool: str(it.Tool), Input: in, Output: out, Truncated: inCut || outCut}
		switch {
		case it.IsError != nil && *it.IsError:
			d.Status, d.IsError = chatjournal.StatusError, true
		case it.Output != nil || it.IsError != nil:
			d.Status = chatjournal.StatusCompleted
		default:
			d.Status = chatjournal.StatusRunning // closed as canceled by the import: nothing will finish it
		}
		rec.Kind, rec.Data = chatjournal.KindItem, d
		return rec, true
	case "error":
		msg, msgCut := chatjournal.Bound(str(it.Text), chatjournal.MaxOutputBytes)
		rec.Kind = chatjournal.KindItem
		rec.Data = chatjournal.ItemData{Type: chatjournal.TypeError, Status: chatjournal.StatusError, Message: msg, Truncated: msgCut}
		return rec, true
	case "stopped", "fast_warning":
		rec.Kind = chatjournal.KindItem
		rec.Data = chatjournal.ItemData{Type: it.Kind, Status: chatjournal.StatusCompleted, Text: text, Truncated: cut}
		return rec, true
	case journalTypeUserNotice:
		// A notice to the person (H7.3a fix round 1): chat-core stores its
		// message as text and {notice_id, title, at} as input; the journal
		// keeps it as the live writer does (journalTurn.Event), the notice
		// line's type with the notice's fields. A time that is not one is
		// left out.
		//
		// The message and title go through what the tool's do (fix round 3,
		// finding 3: tools.NoticeShownText): cleaned, masked, on one line and
		// cut to 200 / 60 runes, so a client cannot put into the journal what
		// NotifyUser would never have published. One with no message left is
		// skipped.
		var in struct {
			NoticeID string `json:"notice_id"`
			Title    string `json:"title"`
			At       string `json:"at"`
		}
		_ = json.Unmarshal(it.Input, &in)
		rawMsg := str(it.Text)
		msg := tools.NoticeShownText(rawMsg, tools.NoticeMessageMaxChars)
		if msg == "" {
			return rec, false
		}
		title := tools.NoticeShownText(in.Title, tools.NoticeTitleMaxChars)
		id, _ := chatjournal.Bound(in.NoticeID, maxListedBytes)
		d := chatjournal.ItemData{Type: journalTypeNotice, Status: chatjournal.StatusCompleted, Text: msg,
			Truncated: tools.NoticeShownText(rawMsg, math.MaxInt) != msg, Title: title, NoticeID: id}
		if at, err := time.Parse(time.RFC3339Nano, in.At); err == nil {
			d.At = at.UTC().Format(time.RFC3339Nano)
		}
		rec.Kind, rec.Data = chatjournal.KindItem, d
		return rec, true
	case journalTypeUserFile:
		// Files handed to the person (H7.3c-1): chat-core stores them as the
		// item's attachments and {file_id, caption, at} as input; the journal
		// keeps them as the live writer does, through the same cleaning as
		// the tool's. One with no file left to name is skipped.
		var in struct {
			FileID  string `json:"file_id"`
			Caption string `json:"caption"`
			At      string `json:"at"`
		}
		_ = json.Unmarshal(it.Input, &in)
		var files []chatjournal.ItemFile
		for _, a := range it.Attachments {
			if len(files) == tools.SendFileCallMax {
				break
			}
			if !validAttachmentID(a.ID) {
				continue
			}
			mimeType, _ := chatjournal.Bound(a.MIME, maxListedBytes)
			files = append(files, chatjournal.ItemFile{AttachmentID: a.ID, Name: tools.SentFileName(a.Name), MIME: mimeType, Size: max(a.Size, 0)})
		}
		if len(files) == 0 {
			return rec, false
		}
		var at *time.Time
		if parsed, err := time.Parse(time.RFC3339Nano, in.At); err == nil {
			at = &parsed
		}
		rec.Kind = chatjournal.KindItem
		rec.Data = journalUserFile(in.FileID, tools.NoticeShownText(in.Caption, tools.SendFileCaptionMaxChars), at, files)
		return rec, true
	case journalTypeUserArtifact:
		// A page shown to the person (H7.3d-1): chat-core stores it as the
		// item's one attachment and {artifact_id, publish_id, version, title,
		// at} as input. One that does not name a version of an artifact and
		// its page is skipped.
		var in struct {
			ArtifactID string `json:"artifact_id"`
			PublishID  string `json:"publish_id"`
			Version    int    `json:"version"`
			Title      string `json:"title"`
			At         string `json:"at"`
		}
		_ = json.Unmarshal(it.Input, &in)
		title := tools.NoticeShownText(in.Title, tools.ArtifactTitleMaxChars)
		if len(it.Attachments) == 0 || !validAttachmentID(it.Attachments[0].ID) || !artifactIDPattern.MatchString(in.ArtifactID) ||
			in.Version < 1 || in.Version > tools.ArtifactVersionsMax || title == "" {
			return rec, false
		}
		ev := router.StreamEvent{NoticeID: in.PublishID, ArtifactID: in.ArtifactID, Version: in.Version, Title: title,
			AttachmentID: it.Attachments[0].ID, Size: max(it.Attachments[0].Size, 0)}
		if parsed, err := time.Parse(time.RFC3339Nano, in.At); err == nil {
			ev.At = &parsed
		}
		rec.Kind, rec.Data = chatjournal.KindItem, journalUserArtifact(ev)
		return rec, true
	case "image":
		d := chatjournal.ItemData{Type: "image_generation", Status: chatjournal.StatusCanceled, Text: text, Truncated: cut}
		if len(it.Attachments) > 0 {
			a := it.Attachments[0]
			d.Status, d.AttachmentID, d.AttachmentName, d.AttachmentMIME = chatjournal.StatusCompleted, a.ID, a.Name, a.MIME
		}
		rec.Kind, rec.Data = chatjournal.KindItem, d
		return rec, true
	case "done":
		d := chatjournal.ItemData{Type: "done", Status: chatjournal.StatusCompleted, CostUSD: it.CostUSD}
		if it.InputTokens != nil {
			d.InputTokens = *it.InputTokens
		}
		if it.OutputTokens != nil {
			d.OutputTokens = *it.OutputTokens
		}
		if ctx := wireItemInput(it.Input); ctx.ContextTokens > 0 && ctx.ContextWindow > 0 {
			d.ContextTokens, d.ContextWindow = ctx.ContextTokens, ctx.ContextWindow
			d.ContextBreakdown = importedContextBreakdown(ctx.ContextBreakdown)
		}
		rec.Kind, rec.Data = chatjournal.KindItem, d
		return rec, true
	case chatjournal.TypeCompact:
		m := wireItemInput(it.Input)
		rec.Kind = chatjournal.KindItem
		rec.Data = chatjournal.ItemData{Type: chatjournal.TypeCompact, Status: chatjournal.StatusCompleted,
			CompactTrigger: m.CompactTrigger, PreTokens: max(m.PreTokens, 0), PostTokens: max(m.PostTokens, 0)}
		return rec, true
	}
	return rec, false
}

// handleChatJournalImport puts a conversation's old history (read by the caller
// from its own store, which the gateway cannot see) into the journal as a fresh
// legacy_import epoch. 409 turn_active when the conversation has a live turn.
func handleChatJournalImport(w http.ResponseWriter, req *http.Request, c *ChatJournal) {
	id := req.PathValue("id")
	if !journalIDPattern.MatchString(id) {
		writeError(w, http.StatusBadRequest, "invalid conversation id")
		return
	}
	var body importRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, maxImportBodyBytes))
	if err := dec.Decode(&body); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "import body too large")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid import body")
		return
	}
	if !importSourcePattern.MatchString(body.Source) {
		writeError(w, http.StatusBadRequest, "invalid source")
		return
	}
	if body.SourceVersion != importSourceVersion {
		writeError(w, http.StatusBadRequest, "unsupported_source_version")
		return
	}
	if len(body.Items) == 0 || len(body.Items) > chatjournal.MaxImportRecords {
		writeError(w, http.StatusBadRequest, "items must hold 1 to 50000 entries")
		return
	}
	if len(body.SourceTip) > 256 {
		writeError(w, http.StatusBadRequest, "source_tip too large")
		return
	}
	recs := make([]chatjournal.LegacyRecord, 0, len(body.Items))
	skipped := 0
	for _, it := range body.Items {
		if !validLegacyID(it.ID) {
			writeError(w, http.StatusBadRequest, "every item needs a printable id of at most 256 bytes")
			return
		}
		rec, ok := legacyRecord(it)
		if !ok {
			skipped++
			continue
		}
		recs = append(recs, rec)
	}
	if len(recs) == 0 {
		writeError(w, http.StatusBadRequest, "no importable items")
		return
	}
	attachMidTurnRows(recs)
	res, err := c.J.ImportLegacy(req.Context(), id, chatjournal.LegacyImport{
		Source: body.Source, SourceVersion: body.SourceVersion, SourceTip: body.SourceTip, Records: recs})
	switch {
	case errors.Is(err, chatjournal.ErrTurnActive):
		writeError(w, http.StatusConflict, "turn_active")
	case errors.Is(err, chatjournal.ErrStaleFence):
		writeError(w, http.StatusConflict, "journal_stale_fence")
	case errors.Is(err, chatjournal.ErrReadOnly):
		writeError(w, http.StatusServiceUnavailable, "journal_read_only")
	case errors.Is(err, chatjournal.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid import")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "journal import failed")
	default:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "session_id": id, "imported": res.Imported, "reason": res.Reason,
			"epoch": res.Epoch, "tip": res.Tip, "dropped": res.Dropped, "truncated_head": res.TruncatedHead, "skipped": skipped})
	}
}

// importedContextBreakdown keeps a stored breakdown only when it is a JSON
// object of bounded size; anything else is dropped, never an import failure.
func importedContextBreakdown(raw json.RawMessage) json.RawMessage {
	var object map[string]json.RawMessage
	if len(raw) == 0 || len(raw) > chatjournal.MaxContextBreakdownBytes || json.Unmarshal(raw, &object) != nil || object == nil {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}
