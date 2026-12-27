package claudesessions

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"

	"amadeus/internal/chatjournal"
	"amadeus/internal/redact"
)

// MaxItemsBytes bounds the visible history handed back (the app saves it with
// one PUT; the backend takes 32 MiB, the legacy import 8). The newest part is
// kept.
const MaxItemsBytes = 8 << 20

const (
	maxLine      = 24 << 20 // a longer line is skipped, and counted
	maxChain     = 1 << 20
	cutNote      = "\n[… kesildi]"
	noResultNote = "Sonuç kaydedilmemiş."
)

// Item is a visible history row in the backend's chat_messages / WireItem
// shape (packages/chat-core/src/transcript.ts): kinds user, text, thinking,
// tool and compact; ids are stable, derived from the line's uuid.
type Item struct {
	ID           string          `json:"id"`
	Kind         string          `json:"kind"`
	Text         *string         `json:"text"`
	Tool         *string         `json:"tool"`
	Input        json.RawMessage `json:"input"`
	Output       *string         `json:"output"`
	IsError      *bool           `json:"is_error"`
	CostUSD      *float64        `json:"cost_usd"`
	InputTokens  *int64          `json:"input_tokens"`
	OutputTokens *int64          `json:"output_tokens"`
}

// History is what a session file shows: the visible rows of the last leaf's
// chain, the title and model, and how many lines could not be read.
type History struct {
	Items          []Item
	ItemsTruncated bool
	SkippedLines   int
	Title          string
	Model          string
	Workdir        string
}

type node struct {
	typ, subtype    string
	parent, logical string
	sidechain, meta bool
	compactSummary  bool
	message         json.RawMessage
	messageID       string // assistant lines of one message share it
	before          string // the conversation line written before this one
	compact         *compactMeta
}

// toolResult is what a tool answered, kept by the id of its call.
type toolResult struct {
	content json.RawMessage
	isError bool
}

// session is the file as read, before the chain is followed.
//
// Calls that ran at the same time do not lie on one chain: each result hangs
// from the line of its own call, and the next message continues from one of
// them. So the results are kept by call id and the lines of an assistant
// message by message id, wherever they hang.
type session struct {
	nodes    map[string]*node
	messages map[string][]string // assistant message id -> its lines, in file order
	results  map[string]toolResult
}

// ReadHistory reads the whole file at path. The caller bounds its size.
func ReadHistory(path string) (History, error) {
	f, err := openNoFollow(path)
	if err != nil {
		return History{}, err
	}
	defer f.Close()
	return readHistory(f)
}

func readHistory(r io.Reader) (History, error) {
	var h History
	s := session{nodes: make(map[string]*node), messages: make(map[string][]string), results: make(map[string]toolResult)}
	var leaf, firstPrompt, custom, generated string
	tooLong, err := eachLine(r, maxLine, func(b []byte) bool {
		if len(bytes.TrimSpace(b)) == 0 {
			return true
		}
		l, ok := parseLine(b)
		if !ok {
			h.SkippedLines++
			return true
		}
		if h.Workdir == "" && l.Cwd != "" {
			h.Workdir = l.Cwd
		}
		if c, g := titleLine(l); c != "" || g != "" {
			if strings.TrimSpace(c) != "" {
				custom = c
			}
			if strings.TrimSpace(g) != "" {
				generated = g
			}
		}
		if firstPrompt == "" {
			firstPrompt, _ = realPrompt(l)
		}
		if l.UUID == "" {
			return true
		}
		if _, dup := s.nodes[l.UUID]; dup {
			return true // the same line written twice: the first one stands
		}
		n := &node{typ: l.Type, subtype: l.Subtype, parent: l.ParentUUID, logical: l.LogicalParentUUID,
			sidechain: l.IsSidechain, meta: l.IsMeta, compactSummary: l.IsCompactSummary, before: leaf, compact: l.CompactMetadata}
		if (l.Type == "user" || l.Type == "assistant") && !l.IsSidechain {
			n.message = l.Message
			leaf = l.UUID
			s.index(l.UUID, n)
		}
		s.nodes[l.UUID] = n
		return true
	})
	if err != nil {
		return History{}, err
	}
	h.SkippedLines += tooLong
	switch {
	case strings.TrimSpace(custom) != "":
		h.Title = oneLineTitle(custom)
	case strings.TrimSpace(generated) != "":
		h.Title = oneLineTitle(generated)
	case firstPrompt != "":
		h.Title = oneLineTitle(firstPrompt)
	}
	h.build(s, leaf)
	return h, nil
}

// index files an assistant line under its message and a user line's tool
// results under their calls.
func (s *session) index(uuid string, n *node) {
	if n.typ == "assistant" {
		var m struct {
			ID string `json:"id"`
		}
		if len(n.message) > 0 && tolerant(n.message, &m) && m.ID != "" {
			n.messageID = m.ID
			s.messages[m.ID] = append(s.messages[m.ID], uuid)
		}
		return
	}
	if !bytes.Contains(n.message, []byte(`"tool_result"`)) {
		return
	}
	_, _, blocks := contentOf(n.message)
	for _, b := range blocks {
		if b.Type == "tool_result" && b.ToolUseID != "" {
			s.results[b.ToolUseID] = toolResult{content: b.Content, isError: b.IsError}
		}
	}
}

// build follows the chain from the leaf to its root. parentUuid is the link;
// a compaction's boundary has none and points back with logicalParentUuid.
// system and attachment lines are links too. A boundary that points to a line
// that is not in the file goes on with the line written before it. A loop or
// any other dangling parent ends the chain.
func (h *History) build(s session, leaf string) {
	var chain []struct {
		uuid string
		n    *node
	}
	seen := make(map[string]bool)
	for cur := leaf; cur != "" && len(chain) < maxChain; {
		n := s.nodes[cur]
		if n == nil || seen[cur] {
			break
		}
		seen[cur] = true
		chain = append(chain, struct {
			uuid string
			n    *node
		}{cur, n})
		next := n.parent
		if next == "" {
			next = n.logical
			if n.typ == "system" && n.subtype == "compact_boundary" && s.nodes[next] == nil {
				next = n.before
			}
		}
		cur = next
	}
	var items []Item
	tools := make(map[string]int) // tool_use id -> index in items
	shown := make(map[string]bool)
	for i := len(chain) - 1; i >= 0; i-- {
		uuid, n := chain[i].uuid, chain[i].n
		switch {
		case n.typ == "system" && n.subtype == "compact_boundary":
			items = append(items, compactItem(uuid, n.compact))
		case n.sidechain || n.meta || n.compactSummary:
		case n.typ == "user":
			items = addUser(items, uuid, n)
		case n.typ == "assistant":
			lines := s.messages[n.messageID]
			if len(lines) == 0 {
				lines = []string{uuid}
			}
			for _, line := range lines {
				if shown[line] {
					continue
				}
				shown[line] = true
				var model string
				items, model = addAssistant(items, tools, line, s.nodes[line])
				if model != "" {
					h.Model = model
				}
			}
		}
	}
	for id, idx := range tools {
		output, isErr := noResultNote, true
		if res, ok := s.results[id]; ok {
			var cut bool
			output, cut = chatjournal.Bound(redact.Text(resultText(res.content)), chatjournal.MaxOutputBytes)
			if cut {
				output += cutNote
			}
			isErr = res.isError
		}
		items[idx].Output, items[idx].IsError = &output, &isErr
	}
	h.Items, h.ItemsTruncated = newestWithin(items, MaxItemsBytes)
}

func strp(s string) *string { return &s }

func compactItem(uuid string, m *compactMeta) Item {
	it := Item{ID: "cc-" + uuid, Kind: "compact"}
	if m != nil {
		in := map[string]any{}
		if m.Trigger == "manual" || m.Trigger == "auto" {
			in["compact_trigger"] = m.Trigger
		}
		if m.PreTokens > 0 {
			in["pre_tokens"] = m.PreTokens
		}
		if len(in) > 0 {
			it.Input, _ = json.Marshal(in)
		}
	}
	return it
}

func addUser(items []Item, uuid string, n *node) []Item {
	_, text, blocks := contentOf(n.message)
	t := userText(text, blocks)
	if t == "" {
		return items
	}
	t, _ = chatjournal.Bound(t, chatjournal.MaxUserBytes)
	return append(items, Item{ID: "cc-" + uuid, Kind: "user", Text: &t})
}

// resultText is a tool result's content: a string, or text blocks (an image
// becomes a short note).
func resultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' {
		return rawString(raw)
	}
	var blocks []rawBlock
	if raw[0] != '[' || !tolerant(raw, &blocks) {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			parts = append(parts, b.Text)
		case "image":
			parts = append(parts, imageNote)
		}
	}
	return strings.Join(parts, "\n")
}

func addAssistant(items []Item, tools map[string]int, uuid string, n *node) ([]Item, string) {
	model, text, blocks := contentOf(n.message)
	if model == "<synthetic>" {
		model = ""
	}
	if blocks == nil {
		if t := strings.TrimSpace(text); t != "" {
			t, _ = chatjournal.Bound(t, chatjournal.MaxTextBytes)
			items = append(items, Item{ID: "cc-" + uuid, Kind: "text", Text: &t})
		}
		return items, model
	}
	for i, b := range blocks {
		id := "cc-" + uuid + "-" + strconv.Itoa(i)
		switch b.Type {
		case "text", "thinking":
			s := b.Text
			if b.Type == "thinking" {
				s = b.Thinking
			}
			if strings.TrimSpace(s) == "" {
				continue
			}
			s, _ = chatjournal.Bound(s, chatjournal.MaxTextBytes)
			items = append(items, Item{ID: id, Kind: b.Type, Text: &s})
		case "tool_use":
			if _, dup := tools[b.ID]; b.Name == "" || dup {
				continue
			}
			items = append(items, Item{ID: id, Kind: "tool", Tool: strp(b.Name), Input: toolInput(b.Input)})
			if b.ID != "" {
				tools[b.ID] = len(items) - 1
			}
		}
	}
	return items, model
}

// toolInput is the call's input with secrets masked and within the journal's
// bound for a tool input.
func toolInput(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return json.RawMessage(`{}`)
	}
	out, err := json.Marshal(maskStrings(v))
	if err != nil {
		return json.RawMessage(`{}`)
	}
	out, _ = chatjournal.BoundJSON(out, chatjournal.MaxToolInputBytes)
	return out
}

func maskStrings(v any) any {
	switch t := v.(type) {
	case string:
		return redact.Text(t)
	case []any:
		for i := range t {
			t[i] = maskStrings(t[i])
		}
	case map[string]any:
		for k := range t {
			t[k] = maskStrings(t[k])
		}
	}
	return v
}

// newestWithin keeps the newest items whose JSON fits in budget.
func newestWithin(items []Item, budget int) ([]Item, bool) {
	size := 0
	from := len(items)
	for from > 0 {
		b, err := json.Marshal(items[from-1])
		if err != nil {
			break
		}
		if size+len(b)+1 > budget {
			break
		}
		size += len(b) + 1
		from--
	}
	return items[from:], from > 0
}
