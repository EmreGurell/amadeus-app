package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// barrierTool opens only once need calls are inside Execute at the same time,
// so every call passing it proves the server ran them concurrently. The
// timeout is a safety net that turns a serialized server into a failing
// result instead of a hung test; it measures nothing.
type barrierTool struct {
	name    string
	mu      sync.Mutex
	need    int
	arrived int
	open    chan struct{}
}

func newBarrierTool(name string, need int) *barrierTool {
	return &barrierTool{name: name, need: need, open: make(chan struct{})}
}

func (b *barrierTool) Name() string { return b.name }
func (b *barrierTool) Schema() tools.Schema {
	return tools.Schema{Name: b.name, Description: "barrier", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (b *barrierTool) Execute(ctx context.Context, input json.RawMessage) tools.Result {
	b.mu.Lock()
	b.arrived++
	if b.arrived == b.need {
		close(b.open)
	}
	b.mu.Unlock()
	select {
	case <-b.open:
		return tools.Ok("geçti " + string(input))
	case <-time.After(10 * time.Second):
		return tools.Fail(tools.ClassTimeout, "bariyer açılmadı: istekler sıraya girdi")
	case <-ctx.Done():
		return tools.Fail(tools.ClassTimeout, "iptal")
	}
}

func postAll(t *testing.T, url string, bodies []string, accept string) []string {
	t.Helper()
	out := make([]string, len(bodies))
	var wg sync.WaitGroup
	for i, body := range bodies {
		wg.Add(1)
		go func(i int, body string) {
			defer wg.Done()
			req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
			if err != nil {
				t.Error(err)
				return
			}
			if accept != "" {
				req.Header.Set("Accept", accept)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			data, _ := io.ReadAll(resp.Body)
			out[i] = string(data)
		}(i, body)
	}
	wg.Wait()
	return out
}

// Concurrent tools/call requests of one session run concurrently: neither
// the HTTP handler, nor Handle, nor the gate puts them in a queue. Both the
// plain JSON reply and the streaming (Accept: text/event-stream) path.
func TestConcurrentToolsCallsRunConcurrently(t *testing.T) {
	for _, accept := range []string{"", "application/json, text/event-stream"} {
		const n = 3
		reg := tools.NewRegistry()
		// Grep is free under the gate's rule table, so no one is asked.
		reg.Register(newBarrierTool("Grep", n))
		s, err := New(reg, WithGate(approval.NewGate(approval.DenyAll)), WithSessionID("s1"))
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(s.HTTPHandler())
		var bodies []string
		for i := 0; i < n; i++ {
			bodies = append(bodies, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"Grep","arguments":{"i":%d}}}`, i, i))
		}
		for i, body := range postAll(t, srv.URL, bodies, accept) {
			if !strings.Contains(body, "geçti") || strings.Contains(body, `"isError":true`) {
				t.Errorf("accept=%q istek %d: %s", accept, i, body)
			}
		}
		srv.Close()
	}
}

// Real tools, one session, many concurrent Reads of one file through the
// bridge: every reply is the file, and the read record (H2.5a) is shared
// without a race. Run under -race.
func TestConcurrentRealReadsOnTheBridge(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("köprü içeriği\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wd, err := tools.NewWorkdir(dir)
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigureFiles(tools.FileScope{Manager: tools.NewFileStateManager(), Session: "s1"})
	s, err := New(tools.NewCoreRegistry(wd), WithGate(approval.NewGate(approval.DenyAll)), WithSessionID("s1"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.HTTPHandler())
	defer srv.Close()

	var bodies []string
	for i := 0; i < 8; i++ {
		// Distinct offsets keep the repeat guard out of this test.
		bodies = append(bodies, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"Read","arguments":{"path":"a.txt","limit":%d}}}`, i, i+1))
	}
	for i, body := range postAll(t, srv.URL, bodies, "") {
		if !strings.Contains(body, "köprü içeriği") || strings.Contains(body, `"isError":true`) {
			t.Errorf("okuma %d: %s", i, body)
		}
	}
}

// H2.6 criterion 2 on the bridge: the third identical tools/call gets the
// warning line, the second does not, and the call is still a success.
func TestRepeatWarningOverToolsCall(t *testing.T) {
	s, _, root := newTestServer(t, WithGate(approval.NewGate(approval.DenyAll)), WithSessionID("s1"))
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("aynı\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	text := func(i int) (string, bool) {
		out := call(t, s, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"Read","arguments":{"path":"a.txt"}}}`, i))
		res := out["result"].(map[string]any)
		content := res["content"].([]any)[0].(map[string]any)
		return content["text"].(string), res["isError"].(bool)
	}
	second := ""
	for i := 1; i <= 3; i++ {
		got, isErr := text(i)
		if isErr {
			t.Fatalf("çağrı %d hata: %s", i, got)
		}
		switch i {
		case 2:
			second = got
		case 3:
			if strings.Contains(second, "[uyarı:") {
				t.Errorf("ikinci çağrıda uyarı: %q", second)
			}
			if !strings.HasSuffix(got, "[uyarı: bu çağrıyı aynı argümanlarla 3. kez yaptın ve sonuç aynı; tekrar etmek yerine farklı bir yol dene]") {
				t.Errorf("üçüncü çağrıda uyarı yok: %q", got)
			}
		}
	}
}

// panicTool panics on every call.
type panicTool struct{ name string }

func (p *panicTool) Name() string { return p.name }
func (p *panicTool) Schema() tools.Schema {
	return tools.Schema{Name: p.name, Description: "panic", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (p *panicTool) Execute(context.Context, json.RawMessage) tools.Result {
	panic("panicTool: istenen panik")
}

// A tool that panics must not end the process. On the streaming path the
// call runs on a goroutine net/http does not recover, so before the registry
// caught tool panics this test took the whole test binary (in production:
// the gateway and every session in it) down. The client gets an error result
// it can read, and the server keeps answering.
func TestToolPanicDoesNotTakeTheServerDown(t *testing.T) {
	for _, accept := range []string{"", "application/json, text/event-stream"} {
		reg := tools.NewRegistry()
		reg.Register(&panicTool{name: "Grep"})
		reg.Register(newBarrierTool("Glob", 1))
		s, err := New(reg, WithGate(approval.NewGate(approval.DenyAll)), WithSessionID("s1"))
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(s.HTTPHandler())
		boom := postAll(t, srv.URL, []string{`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"Grep","arguments":{}}}`}, accept)[0]
		if !strings.Contains(boom, `"isError":true`) || !strings.Contains(boom, "beklenmedik") || !strings.Contains(boom, `"id":7`) {
			t.Errorf("accept=%q panik cevabı: %s", accept, boom)
		}
		after := postAll(t, srv.URL, []string{`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"Glob","arguments":{}}}`}, accept)[0]
		if !strings.Contains(after, "geçti") {
			t.Errorf("accept=%q panikten sonraki istek: %s", accept, after)
		}
		srv.Close()
	}
}

func TestInternalErrorForKeepsTheRequestID(t *testing.T) {
	for body, want := range map[string]string{
		`{"jsonrpc":"2.0","id":42,"method":"tools/call"}`:    `"id":42`,
		`{"jsonrpc":"2.0","id":"a-1","method":"tools/call"}`: `"id":"a-1"`,
		`bozuk`: `"id":null`,
		`{"jsonrpc":"2.0","method":"tools/call"}`:              `"id":null`,
		`{"jsonrpc":"2.0","id":{"a":1},"method":"tools/call"}`: `"id":null`,
		`{"jsonrpc":"2.0","id":true,"method":"tools/call"}`:    `"id":null`,
		`{"jsonrpc":"2.0","id":-3,"method":"tools/call"}`:      `"id":-3`,
	} {
		got := string(internalErrorFor([]byte(body)))
		if !strings.Contains(got, want) || !strings.Contains(got, `"code":-32603`) || !json.Valid([]byte(got)) {
			t.Errorf("internalErrorFor(%s) = %s, want %s", body, got, want)
		}
	}
}
