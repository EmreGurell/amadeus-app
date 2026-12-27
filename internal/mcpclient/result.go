package mcpclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"amadeus/internal/harness/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToToolResult converts an external MCP server's CallToolResult into
// Amadeus's own tools.Result (design doc 4.3's "zengin tool sonucu"). This
// is the ONLY place an *mcp.CallToolResult is converted into Amadeus's
// vocabulary - every other package (mcpserver, the harness loop, a future
// mediation executor) deals in tools.Result, never the SDK type directly.
//
// Output is a best-effort plain-text summary (every TextContent block's
// text, joined by newlines) so anything that only reads Output - logs, the
// receipt system - still sees something readable; the real content lives
// in the returned Result's Content/StructuredContent fields.
//
// _meta is passed through in full for now - design doc 4.3 says only
// "permitted" _meta should reach a caller, but does not yet define an
// allowlist. Filtering that before Meta ever reaches an untrusted CLI is a
// prerequisite for OA-02 phases 7/8, not decided here.
func ToToolResult(res *mcp.CallToolResult) (tools.Result, error) {
	if res == nil {
		return tools.Result{}, fmt.Errorf("mcpclient: ToToolResult: nil result")
	}

	// Bounded before anything is copied (H3.6h fix 8): at most
	// maxResultBlocks blocks, each text cut at maxBlockTextBytes, the blocks
	// together within maxResultBytes. What is left out is said in a text
	// block of its own, so the caller still knows the result is not whole.
	var textParts []string
	content := make([]json.RawMessage, 0, min(len(res.Content), maxResultBlocks+1))
	budget := maxResultBytes
	add := func(c mcp.Content, i int) error {
		raw, err := c.MarshalJSON()
		if err != nil {
			return fmt.Errorf("mcpclient: marshal content block %d: %w", i, err)
		}
		content = append(content, raw)
		budget -= len(raw)
		if tc, ok := c.(*mcp.TextContent); ok {
			textParts = append(textParts, tc.Text)
		}
		return nil
	}
	note := func(text string) {
		raw, _ := (&mcp.TextContent{Text: text}).MarshalJSON()
		content = append(content, raw)
		textParts = append(textParts, text)
	}
	overBudget := 0
	for i, c := range res.Content {
		if i >= maxResultBlocks {
			note(fmt.Sprintf("[%d içerik bloğu, blok sayısı sınırını (%d) aştığı için atlandı]", len(res.Content)-maxResultBlocks, maxResultBlocks))
			break
		}
		c = boundBlock(c)
		if blockSize(c) > budget {
			overBudget++
			continue
		}
		if err := add(c, i); err != nil {
			return tools.Result{}, err
		}
	}
	if overBudget > 0 {
		note(fmt.Sprintf("[%d içerik bloğu, sonuç boyutu sınırını (%s) aştığı için atlandı]", overBudget, sizeText(maxResultBytes)))
	}

	result := tools.Result{
		Output:  strings.Join(textParts, "\n"),
		IsError: res.IsError,
		Content: content,
	}
	if res.StructuredContent != nil {
		w := &cappedBuffer{max: maxResultBytes}
		err := encodeBounded(w, res.StructuredContent, 0)
		switch {
		case w.over:
			// Cut JSON is not JSON: the structured value is left out and its
			// head is a text block ending with the line that says so.
			note(cutUTF8(string(w.buf), maxResultBytes) + fmt.Sprintf("\n[yapısal içerik %s sınırında kırpıldı]", sizeText(maxResultBytes)))
			result.Output, result.Content = strings.Join(textParts, "\n"), content
		case err != nil:
			return tools.Result{}, fmt.Errorf("mcpclient: marshal structured content: %w", err)
		default:
			result.StructuredContent = json.RawMessage(w.buf)
		}
	}
	if len(res.Meta) > 0 {
		result.Meta = map[string]any(res.Meta)
	}
	return result, nil
}

// boundBlock is c with a text longer than maxBlockTextBytes cut, the cut
// said at its end. Other blocks are returned as they are.
func boundBlock(c mcp.Content) mcp.Content {
	mark := fmt.Sprintf("\n[metin %s sınırında kırpıldı]", sizeText(maxBlockTextBytes))
	switch b := c.(type) {
	case *mcp.TextContent:
		if len(b.Text) > maxBlockTextBytes {
			cut := *b
			cut.Text = cutUTF8(b.Text, maxBlockTextBytes) + mark
			return &cut
		}
	case *mcp.EmbeddedResource:
		if b.Resource != nil && len(b.Resource.Text) > maxBlockTextBytes {
			resource := *b.Resource
			resource.Text = cutUTF8(resource.Text, maxBlockTextBytes) + mark
			cut := *b
			cut.Resource = &resource
			return &cut
		}
	}
	return c
}

// blockSize is about how many bytes c's JSON takes, worked out without
// encoding it: binary data counted as base64.
func blockSize(c mcp.Content) int {
	const overhead = 64
	b64 := func(n int) int { return (n + 2) / 3 * 4 }
	switch b := c.(type) {
	case *mcp.TextContent:
		return len(b.Text) + overhead
	case *mcp.ImageContent:
		return b64(len(b.Data)) + len(b.MIMEType) + overhead
	case *mcp.AudioContent:
		return b64(len(b.Data)) + len(b.MIMEType) + overhead
	case *mcp.ResourceLink:
		return len(b.URI) + len(b.Name) + len(b.Title) + len(b.Description) + len(b.MIMEType) + overhead
	case *mcp.EmbeddedResource:
		if b.Resource == nil {
			return overhead
		}
		return len(b.Resource.URI) + len(b.Resource.MIMEType) + len(b.Resource.Text) + b64(len(b.Resource.Blob)) + overhead
	}
	return overhead
}

// cutUTF8 is s cut to at most max bytes, never inside a character.
func cutUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	s = s[:max]
	for len(s) > 0 {
		r, size := utf8.DecodeLastRuneInString(s)
		if r != utf8.RuneError || size > 1 {
			break
		}
		s = s[:len(s)-1]
	}
	return s
}

// errCapped stops writing past cappedBuffer's max.
var errCapped = errors.New("mcpclient: sınır")

// cappedBuffer keeps the first max bytes written to it and then fails the
// write.
type cappedBuffer struct {
	buf  []byte
	max  int
	over bool
}

func (w *cappedBuffer) Write(p []byte) (int, error) {
	if room := w.max - len(w.buf); len(p) > room {
		w.buf = append(w.buf, p[:max(room, 0)]...)
		w.over = true
		return 0, errCapped
	}
	w.buf = append(w.buf, p...)
	return len(p), nil
}

// maxStructuredDepth bounds encodeBounded's recursion.
const maxStructuredDepth = 512

// encodeBounded writes v as JSON into w piece by piece (keys sorted, as
// encoding/json writes them), so encoding stops as soon as w is full
// instead of building the whole value first: encoding/json's Encoder
// marshals all of it before its single Write.
func encodeBounded(w *cappedBuffer, v any, depth int) error {
	if depth > maxStructuredDepth {
		return errors.New("mcpclient: yapısal içerik çok derin")
	}
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if _, err := w.Write([]byte{'{'}); err != nil {
			return err
		}
		for i, k := range keys {
			if i > 0 {
				if _, err := w.Write([]byte{','}); err != nil {
					return err
				}
			}
			if err := encodeLeaf(w, k); err != nil {
				return err
			}
			if _, err := w.Write([]byte{':'}); err != nil {
				return err
			}
			if err := encodeBounded(w, x[k], depth+1); err != nil {
				return err
			}
		}
		_, err := w.Write([]byte{'}'})
		return err
	case []any:
		if _, err := w.Write([]byte{'['}); err != nil {
			return err
		}
		for i, e := range x {
			if i > 0 {
				if _, err := w.Write([]byte{','}); err != nil {
					return err
				}
			}
			if err := encodeBounded(w, e, depth+1); err != nil {
				return err
			}
		}
		_, err := w.Write([]byte{']'})
		return err
	}
	return encodeLeaf(w, v)
}

// encodeLeaf writes one value encoding/json encodes whole: a string, a
// number, a bool, null, or a value of another type. A string longer than
// the room left is not encoded at all (its JSON is at least as long).
func encodeLeaf(w *cappedBuffer, v any) error {
	if s, ok := v.(string); ok && len(s) > w.max-len(w.buf) {
		w.over = true
		w.buf = append(w.buf, cutUTF8(s, max(w.max-len(w.buf), 0))...)
		return errCapped
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(raw)
	return err
}
