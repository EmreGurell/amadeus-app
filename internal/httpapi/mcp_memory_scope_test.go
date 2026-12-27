package httpapi

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/memory"
)

// mcpMemoryCall posts one tools/call for the Memory tool over /v1/mcp and
// answers any approval it parks on, so the call returns. The query carries an
// agent id and project hints the way a hostile or merely chatty client could.
func mcpMemoryCall(t *testing.T, f *harnessFixture, query, args string) map[string]any {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"Memory","arguments":` + args + `}}`
	done := make(chan map[string]any, 1)
	go func() {
		w := f.do(t, http.MethodPost, "/v1/mcp?"+query, body)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		done <- out
	}()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case out := <-done:
			return out
		case <-deadline:
			t.Fatal("Memory çağrısı dönmedi")
		default:
			for _, p := range f.broker.Pending() {
				_ = f.broker.Decide(p.ID, "once")
			}
			time.Sleep(time.Millisecond)
		}
	}
}

// H4.1b: /v1/mcp sees the shared memory layer alone. The agent id is the
// client's own claim and the endpoint has no project, so neither may open the
// agent or project layer. Removing MemorySharedOnly in bridgeSessions.acquire
// must fail this test.
func TestMCPMemoryIsSharedLayerOnly(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	mem, err := memory.Open(filepath.Join(t.TempDir(), "mem"))
	if err != nil {
		t.Fatal(err)
	}
	f.deps.Engine.Memory = mem

	// "hera" is a real agent id; the project hints are not parameters of this
	// endpoint and must not matter.
	query := "session=s1&workdir=" + f.workDir + "&agent_id=hera&project=3&project_id=3&chat_project_id=3"

	list := f.do(t, http.MethodPost, "/v1/mcp?"+query, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if list.Code != http.StatusOK {
		t.Fatalf("tools/list = %d: %s", list.Code, list.Body.String())
	}
	var listed struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				InputSchema struct {
					Properties map[string]struct {
						Enum []string `json:"enum"`
					} `json:"properties"`
				} `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &listed); err != nil {
		t.Fatalf("tools/list çözümlenemedi: %v: %s", err, list.Body.String())
	}
	found := false
	for _, tool := range listed.Result.Tools {
		if tool.Name != "Memory" {
			continue
		}
		found = true
		if got := tool.InputSchema.Properties["scope"].Enum; !reflect.DeepEqual(got, []string{"shared"}) {
			t.Fatalf("Memory scope enum = %v, want [shared]", got)
		}
	}
	if !found {
		t.Fatalf("Memory aracı listede yok: %s", list.Body.String())
	}

	// A write that names the agent layer is refused.
	out := mcpMemoryCall(t, f, query, `{"action":"add","scope":"agent","content":"ajan sızıntısı"}`)
	result, _ := out["result"].(map[string]any)
	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("scope: agent yazımı reddedilmedi: %v", out)
	}
	for _, dir := range []string{"agents", "projects"} {
		if _, err := os.Stat(filepath.Join(mem.Dir(), dir)); !os.IsNotExist(err) {
			t.Fatalf("%s/ oluştu (err=%v)", dir, err)
		}
	}

	// A write without a scope lands in the shared layer, not the agent's.
	out = mcpMemoryCall(t, f, query, `{"action":"add","content":"ortak not"}`)
	result, _ = out["result"].(map[string]any)
	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("scope'suz yazım hata verdi: %v", out)
	}
	if got, _ := mem.Read(memory.FileMemory); !strings.Contains(got, "ortak not") {
		t.Fatalf("ortak katman = %q", got)
	}
	for _, dir := range []string{"agents", "projects"} {
		if _, err := os.Stat(filepath.Join(mem.Dir(), dir)); !os.IsNotExist(err) {
			t.Fatalf("scope'suz yazımdan sonra %s/ oluştu (err=%v)", dir, err)
		}
	}
}
