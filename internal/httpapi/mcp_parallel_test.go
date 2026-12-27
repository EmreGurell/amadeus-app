package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/knowledgegraph"
)

// barrierGraph stands in for the knowledge graph behind CodeGraph: a query
// returns only once need queries are in flight at the same time, so every
// reply proves /v1/mcp ran the calls concurrently. The timeout is a safety
// net that turns serialization into a failing reply; it measures nothing.
type barrierGraph struct {
	mu      sync.Mutex
	need    int
	arrived int
	open    chan struct{}
}

func (g *barrierGraph) Query(ctx context.Context, _ string, q knowledgegraph.Query) (string, error) {
	g.mu.Lock()
	g.arrived++
	if g.arrived == g.need {
		close(g.open)
	}
	g.mu.Unlock()
	select {
	case <-g.open:
		return "graf yanıtı: " + q.Question, nil
	case <-time.After(10 * time.Second):
		return "", fmt.Errorf("bariyer açılmadı: istekler sıraya girdi")
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// Concurrent tools/call requests to /v1/mcp for ONE session run at the same
// time: bridgeSessions holds its lock only to find the session, and nothing
// below it queues the calls.
func TestMCPConcurrentToolsCallsOfOneSessionRunConcurrently(t *testing.T) {
	const n = 3
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	f.deps.Engine.KnowledgeGraph = &barrierGraph{need: n, open: make(chan struct{})}

	// The first message builds the session; the concurrent ones reuse it.
	if w := f.rpc(t, "s1", f.workDir, `{"jsonrpc":"2.0","id":0,"method":"tools/list"}`); w.Code != http.StatusOK {
		t.Fatalf("tools/list = %d: %s", w.Code, w.Body.String())
	}
	bodies := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := f.rpc(t, "s1", f.workDir, fmt.Sprintf(
				`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"CodeGraph","arguments":{"question":"soru %d"}}}`, i+1, i))
			bodies[i] = w.Body.String()
		}(i)
	}
	wg.Wait()
	for i, body := range bodies {
		if !strings.Contains(body, fmt.Sprintf("graf yanıtı: soru %d", i)) || strings.Contains(body, `"isError":true`) {
			t.Errorf("istek %d: %s", i, body)
		}
	}
}

// H2.6 criterion 2 end to end on /v1/mcp: the session's registry lives as
// long as the session, so the third identical Read of three separate HTTP
// requests carries the warning.
func TestMCPThirdIdenticalCallIsWarned(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	if err := os.WriteFile(filepath.Join(f.workDir, "notes.md"), []byte("durum: aynı"), 0o600); err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for i := 1; i <= 3; i++ {
		w := f.rpc(t, "s1", f.workDir, fmt.Sprintf(
			`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"Read","arguments":{"path":"notes.md"}}}`, i))
		if w.Code != http.StatusOK {
			t.Fatalf("tools/call %d = %d: %s", i, w.Code, w.Body.String())
		}
		bodies = append(bodies, w.Body.String())
	}
	const warning = "[uyarı: bu çağrıyı aynı argümanlarla 3. kez yaptın ve sonuç aynı; tekrar etmek yerine farklı bir yol dene]"
	if strings.Contains(bodies[1], "[uyarı:") {
		t.Errorf("ikinci çağrıda uyarı: %s", bodies[1])
	}
	if !strings.Contains(bodies[2], warning) || !strings.Contains(bodies[2], "durum: aynı") || strings.Contains(bodies[2], `"isError":true`) {
		t.Errorf("üçüncü çağrı: %s", bodies[2])
	}
}
