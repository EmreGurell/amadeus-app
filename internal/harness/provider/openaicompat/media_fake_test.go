package openaicompat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"amadeus/internal/harness"
)

// mapMedia is an in-memory harness.MediaReader.
type mapMedia map[string][]byte

func (m mapMedia) ReadMedia(d string) ([]byte, error) {
	if b, ok := m[d]; ok {
		return b, nil
	}
	return nil, errors.New("yok")
}

func (m mapMedia) add(data string, w, h int) harness.MediaRef {
	sum := sha256.Sum256([]byte(data))
	d := hex.EncodeToString(sum[:])
	m[d] = []byte(data)
	return harness.MediaRef{MIME: "image/png", SHA256: d, Width: w, Height: h, Bytes: len(data), Name: data + ".png"}
}

// imageTurn: a result with two images, a parallel result whose blob is gone,
// a text result and an error result with a stray reference.
func imageTurn(media mapMedia) []harness.Message {
	a, b := media.add("alfa", 10, 20), media.add("beta", 30, 40)
	gone := harness.MediaRef{MIME: "image/png", SHA256: strings.Repeat("0", 64), Width: 7, Height: 8, Name: "gone.png"}
	return []harness.Message{
		{Role: harness.RoleUser, Content: "bak"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{
			{ID: "t1", Name: "ReadMediaFile", Input: json.RawMessage(`{"path":"alfa.png"}`)},
			{ID: "t2", Name: "ReadMediaFile", Input: json.RawMessage(`{"path":"x"}`)},
			{ID: "t3", Name: "Read", Input: json.RawMessage(`{"path":"y"}`)},
			{ID: "t4", Name: "ReadMediaFile", Input: json.RawMessage(`{"path":"z"}`)},
		}},
		{Role: harness.RoleTool, ToolCallID: "t1", ToolName: "ReadMediaFile", Content: "iki görsel", Media: []harness.MediaRef{a, b}},
		{Role: harness.RoleTool, ToolCallID: "t2", ToolName: "ReadMediaFile", Content: "silinmiş", Media: []harness.MediaRef{gone}},
		{Role: harness.RoleTool, ToolCallID: "t3", ToolName: "Read", Content: "metin"},
		{Role: harness.RoleTool, ToolCallID: "t4", ToolName: "ReadMediaFile", Content: "invalid_input: bozuk", IsError: true, Media: []harness.MediaRef{a}},
	}
}
