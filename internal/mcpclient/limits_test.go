package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// H3.6h fix 8: what a server sends is bounded while it is read.

func setLimit(t *testing.T, p *int, v int) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// A server listing more pages, or more tools, than the client reads is
// refused whole; its remaining pages are never fetched.
func TestListToolsIsBounded(t *testing.T) {
	ctx := context.Background()
	session, err := Dial(ctx, "s1", testServerConnection(t, nil)) // 5 tools, one a page
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer session.Close()

	setLimit(t, &maxToolPages, 3)
	if _, err := session.ListTools(ctx); !errors.Is(err, ErrToolListTooLarge) {
		t.Fatalf("past the page bound: %v", err)
	}
	maxToolPages = 16
	setLimit(t, &maxListedTools, 2)
	if _, err := session.ListTools(ctx); !errors.Is(err, ErrToolListTooLarge) {
		t.Fatalf("past the tool bound: %v", err)
	}
	maxListedTools = 256
	if tools, err := session.ListTools(ctx); err != nil || len(tools) != 5 {
		t.Fatalf("within the bounds: %d tools, %v", len(tools), err)
	}
}

// 10,000 tools over HTTP: refused, and only the first pages were asked for.
func TestListToolsStopsReadingPages(t *testing.T) {
	impl := &mcp.Implementation{Name: "many", Version: "0.0.1"}
	var pages int
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		server := mcp.NewServer(impl, &mcp.ServerOptions{PageSize: 100})
		for i := 0; i < 10_000; i++ {
			server.AddTool(&mcp.Tool{Name: fmt.Sprintf("t%05d", i), InputSchema: map[string]any{"type": "object"}},
				func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					return &mcp.CallToolResult{}, nil
				})
		}
		return server
	}, nil)
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			if bytes.Contains(body, []byte(`"method":"tools/list"`)) {
				mu.Lock()
				pages++
				mu.Unlock()
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	ctx := context.Background()
	session, err := Dial(ctx, "s1", map[string]any{"transport": "http", "url": srv.URL})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer session.Close()
	if _, err := session.ListTools(ctx); !errors.Is(err, ErrToolListTooLarge) {
		t.Fatalf("10,000 tools: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if pages != 3 {
		t.Fatalf("asked for %d pages, want the client to stop at the tool bound (3 pages of 100)", pages)
	}
}

// An HTTP answer past the message bound fails the call with an error that
// names no address, as a JSON body and as an event stream; the session
// stays usable for a small one.
func TestHTTPMessageIsBounded(t *testing.T) {
	for _, jsonResponse := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%v", jsonResponse), func(t *testing.T) {
			impl := &mcp.Implementation{Name: "big", Version: "0.0.1"}
			handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
				server := mcp.NewServer(impl, nil)
				server.AddTool(&mcp.Tool{Name: "big", InputSchema: map[string]any{"type": "object"}},
					func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
						return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("x", 64<<10)}}}, nil
					})
				server.AddTool(&mcp.Tool{Name: "small", InputSchema: map[string]any{"type": "object"}},
					func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
						return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
					})
				return server
			}, &mcp.StreamableHTTPOptions{JSONResponse: jsonResponse})
			srv := httptest.NewServer(handler)
			defer srv.Close()
			setLimit(t, &maxMessageBytes, 16<<10)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			session, err := Dial(ctx, "s1", map[string]any{"transport": "http", "url": srv.URL})
			if err != nil {
				t.Fatalf("Dial: %v", err)
			}
			defer session.Close()
			start := time.Now()
			_, err = session.CallTool(ctx, "big", map[string]any{})
			if err == nil {
				t.Fatal("a 64 KiB answer passed a 16 KiB bound")
			}
			if time.Since(start) > 10*time.Second {
				t.Fatalf("the refused answer took %s", time.Since(start))
			}
			if strings.Contains(err.Error(), strings.TrimPrefix(srv.URL, "http://")) {
				t.Fatalf("error names the address: %v", err)
			}
			t.Logf("refused: %v", err)
		})
	}
}

// A stdio line past the message bound fails the session's read.
func TestStdioLineIsBounded(t *testing.T) {
	setLimit(t, &maxMessageBytes, 4<<10)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	session, err := Dial(ctx, "s1", testServerConnection(t, map[string]any{"BIG": strings.Repeat("y", 16<<10)}))
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer session.Close()
	if _, err := session.CallTool(ctx, "echo_env", map[string]any{"key": "BIG"}); err == nil {
		t.Fatal("a 16 KiB line passed a 4 KiB bound")
	}
}

// boundedReader counts a message between its separators only.
func TestBoundedReaderModes(t *testing.T) {
	read := func(mode boundMode, max int, in string) error {
		r := &boundedReader{r: strings.NewReader(in), max: max, mode: mode}
		buf := make([]byte, 7)
		for {
			_, err := r.Read(buf)
			if err != nil {
				if err.Error() == "EOF" {
					return nil
				}
				return err
			}
		}
	}
	if err := read(boundLine, 5, "abcde\nabcde\n"); err != nil {
		t.Fatalf("lines within the bound: %v", err)
	}
	if err := read(boundLine, 5, "abcdef\n"); !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("a long line: %v", err)
	}
	if err := read(boundEvent, 10, "data: abc\r\n\r\ndata: abc\n\n"); err != nil {
		t.Fatalf("events within the bound: %v", err)
	}
	if err := read(boundEvent, 10, "data: abc\ndata: abc\n\n"); !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("one event of two lines past the bound: %v", err)
	}
	if err := read(boundWhole, 10, "0123456789\n0"); !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("a body past the bound: %v", err)
	}
}

// A result is bounded before it is copied: blocks, block text, total size,
// structured content; what is left out is said.
func TestToToolResultIsBounded(t *testing.T) {
	setLimit(t, &maxBlockTextBytes, 100)
	setLimit(t, &maxResultBytes, 100_000)
	var blocks []mcp.Content
	for i := 0; i < 70; i++ {
		blocks = append(blocks, &mcp.TextContent{Text: "b"})
	}
	res, err := ToToolResult(&mcp.CallToolResult{Content: blocks})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Content) != maxResultBlocks+1 || !strings.Contains(res.Output, "6 içerik bloğu, blok sayısı sınırını (64) aştığı için atlandı") {
		t.Fatalf("%d blocks, output %q", len(res.Content), res.Output)
	}

	maxResultBytes = 1000
	res, err = ToToolResult(&mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: strings.Repeat("ç", 200)},
		&mcp.ImageContent{Data: make([]byte, 2000), MIMEType: "image/png"},
		&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "mem://a", Text: strings.Repeat("r", 300)}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "[metin 100 bayt sınırında kırpıldı]") || strings.Count(strings.SplitN(res.Output, "\n", 2)[0], "ç") != 50 {
		t.Fatalf("long text: %q", res.Output)
	}
	if !strings.Contains(res.Output, "1 içerik bloğu, sonuç boyutu sınırını") {
		t.Fatalf("over the total: %q", res.Output)
	}
	var embedded struct {
		Resource struct{ Text string } `json:"resource"`
	}
	_ = json.Unmarshal(res.Content[1], &embedded)
	if len(embedded.Resource.Text) > 150 {
		t.Fatalf("embedded text %d bytes", len(embedded.Resource.Text))
	}

	res, err = ToToolResult(&mcp.CallToolResult{StructuredContent: map[string]any{"rows": []any{strings.Repeat("s", 2000)}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.StructuredContent != nil || !strings.HasSuffix(res.Output, "[yapısal içerik 1000 bayt sınırında kırpıldı]") || len(res.Output) > 1100 {
		t.Fatalf("structured over the bound: %d bytes, %q…", len(res.Output), res.Output[:min(80, len(res.Output))])
	}
	res, err = ToToolResult(&mcp.CallToolResult{StructuredContent: map[string]any{"b": 9007199254740993.0, "a": []any{"x", true, nil}}})
	if err != nil || string(res.StructuredContent) != `{"a":["x",true,null],"b":9007199254740992}` {
		t.Fatalf("structured within the bound: %s %v", res.StructuredContent, err)
	}
}
