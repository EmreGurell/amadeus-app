package lsp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The test binary is its own fake language server: started with FAKE_LSP set
// it speaks just enough LSP over stdin and stdout. FAKE_OPTS is a comma list:
//
//	crash=<file>   exit(3) on definition while <file> does not exist (creates it)
//	crashalways    exit(3) on definition
//	child=<file>   start a child in the group, write its pid to <file>
//	hang           never answer textDocument requests
//	diag=<n>       n diagnostics for every file (default: 1 when the opened
//	               text contains BAD, else none), by pull (Go) or tsserverRequest (TS)
//	nopull         textDocument/diagnostic is "method not found"
//	pullnull       the pull report is null
//	pullunchanged  the pull report is "unchanged"
//	synfail        the syntactic tsserverRequest fails (JSON-RPC error)
//	semfail        the semantic tsserverRequest answers success:false
//	stalepub       publish stale, empty diagnostics at didOpen and didClose
//	applyedit      send workspace/applyEdit after initialized
//	badframe       answer references with a broken frame
//	log=<file>     append "method json-params" per message received
//	slowinit=<ms>  wait before answering initialize
//	inferred       projectInfo says the file is in an inferred project
//	infofail       projectInfo fails (JSON-RPC error)
//
// A file whose text holds HANGDIAG gets no diagnostics answer, CRASHDIAG makes
// the server exit(3) when asked, SLOWDIAG delays the answer by 400 ms.
func TestMain(m *testing.M) {
	if os.Getenv("FAKE_LSP") != "" {
		fakeMain()
		return
	}
	os.Exit(m.Run())
}

func fakeMain() {
	opts := map[string]string{}
	for _, kv := range strings.Split(os.Getenv("FAKE_OPTS"), ",") {
		k, v, _ := strings.Cut(kv, "=")
		opts[k] = v
	}
	var logMu sync.Mutex
	logf := func(format string, a ...any) {
		if f := opts["log"]; f != "" {
			logMu.Lock()
			defer logMu.Unlock()
			fh, err := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err == nil {
				fmt.Fprintf(fh, format+"\n", a...)
				fh.Close()
			}
		}
	}
	var outMu sync.Mutex
	out := bufio.NewWriter(os.Stdout)
	send := func(v any) {
		b, _ := json.Marshal(v)
		outMu.Lock()
		defer outMu.Unlock()
		_ = WriteFrame(out, b)
		_ = out.Flush()
	}
	if f := opts["child"]; f != "" {
		c := exec.Command("/bin/sleep", "300")
		_ = c.Start()
		_ = os.WriteFile(f, []byte(strconv.Itoa(c.Process.Pid)), 0o600)
	}
	texts := map[string]string{}
	in := bufio.NewReader(os.Stdin)
	for {
		body, err := ReadFrame(in, MaxMessage)
		if err != nil {
			return
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
		}
		_ = json.Unmarshal(body, &m)
		if m.Method == "" {
			logf("response %s", m.Result)
			continue
		}
		logf("%s %s", m.Method, m.Params)
		reply := func(result any) { send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result}) }
		switch m.Method {
		case "initialize":
			if v := opts["slowinit"]; v != "" {
				ms, _ := strconv.Atoi(v)
				time.Sleep(time.Duration(ms) * time.Millisecond)
			}
			reply(map[string]any{"capabilities": map[string]any{"definitionProvider": true}})
		case "initialized":
			if _, ok := opts["applyedit"]; ok {
				send(map[string]any{"jsonrpc": "2.0", "id": 900, "method": "workspace/applyEdit", "params": map[string]any{"edit": map[string]any{}}})
			}
			send(map[string]any{"jsonrpc": "2.0", "id": 901, "method": "workspace/configuration", "params": map[string]any{"items": []any{map[string]any{}, map[string]any{}}}})
		case "shutdown":
			reply(nil)
		case "exit":
			os.Exit(0)
		case "textDocument/didOpen":
			var p struct {
				TextDocument struct {
					URI  string `json:"uri"`
					Text string `json:"text"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(m.Params, &p)
			texts[p.TextDocument.URI] = p.TextDocument.Text
			if _, ok := opts["stalepub"]; ok {
				send(map[string]any{"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics", "params": map[string]any{"uri": p.TextDocument.URI, "diagnostics": []any{}}})
			}
		case "textDocument/didClose":
			var p struct {
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(m.Params, &p)
			delete(texts, p.TextDocument.URI)
			if _, ok := opts["stalepub"]; ok {
				send(map[string]any{"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics", "params": map[string]any{"uri": p.TextDocument.URI, "diagnostics": []any{}}})
			}
		case "textDocument/diagnostic":
			if _, ok := opts["nopull"]; ok {
				send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32601, "message": "method not found"}})
				continue
			}
			var p struct {
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(m.Params, &p)
			if diagMarkers(texts[p.TextDocument.URI]) {
				continue
			}
			var items []any
			for i := 0; i < diagCount(opts, texts[p.TextDocument.URI]); i++ {
				items = append(items, map[string]any{"range": map[string]any{"start": map[string]any{"line": i, "character": 2}}, "severity": 1 + i%2, "message": fmt.Sprintf("problem %d\nsecond line token=sk-abc123def456ghi789", i), "source": "fake", "code": 2322})
			}
			// gopls leaves "kind" empty (measured); the options make it say less.
			if _, ok := opts["pullnull"]; ok {
				reply(nil)
				continue
			}
			if _, ok := opts["pullunchanged"]; ok {
				reply(map[string]any{"kind": "unchanged", "resultId": "1"})
				continue
			}
			if items == nil {
				items = []any{}
			}
			reply(map[string]any{"kind": "", "items": items})
		case "workspace/executeCommand":
			var p struct {
				Command   string            `json:"command"`
				Arguments []json.RawMessage `json:"arguments"`
			}
			_ = json.Unmarshal(m.Params, &p)
			var name string
			var args struct {
				File string `json:"file"`
			}
			if len(p.Arguments) > 1 {
				_ = json.Unmarshal(p.Arguments[0], &name)
				_ = json.Unmarshal(p.Arguments[1], &args)
			}
			if p.Command == "gopls.packages" {
				var a struct{ Files []string }
				_ = json.Unmarshal(p.Arguments[0], &a)
				var pkgs []any
				if _, ok := opts["nopkgs"]; !ok {
					pkgs = append(pkgs, map[string]any{"Path": "x", "ModulePath": "x"})
				}
				reply(map[string]any{"Packages": pkgs, "Module": map[string]any{"x": map[string]any{"Path": "x", "GoMod": a.Files[0] + "/go.mod"}}})
				continue
			}
			text := texts["file://"+args.File]
			if name == "projectInfo" {
				if _, ok := opts["infofail"]; ok {
					send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": 1, "message": "boom"}})
					continue
				}
				cfg := "/dev/null/inferredProject1*"
				if _, ok := opts["inferred"]; !ok {
					cfg = "/project/tsconfig.json"
				}
				reply(map[string]any{"type": "response", "command": name, "success": true, "body": map[string]any{"configFileName": cfg}})
				continue
			}
			if (name == "syntacticDiagnosticsSync" || name == "semanticDiagnosticsSync") && diagMarkers(text) {
				continue
			}
			switch name {
			case "syntacticDiagnosticsSync":
				if _, ok := opts["synfail"]; ok {
					send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": 1, "message": "boom"}})
					continue
				}
				body := []any{}
				if strings.Contains(text, "SYNTAX") {
					body = append(body, map[string]any{"start": map[string]any{"line": 1, "offset": 1}, "end": map[string]any{"line": 1, "offset": 2}, "text": "';' expected.", "code": 1005, "category": "error"})
				}
				reply(map[string]any{"type": "response", "command": name, "success": true, "body": body})
			case "semanticDiagnosticsSync":
				if _, ok := opts["semfail"]; ok {
					reply(map[string]any{"type": "response", "command": name, "success": false, "message": "no project"})
					continue
				}
				body := []any{}
				for i := 0; i < diagCount(opts, text); i++ {
					cat := "error"
					if i%2 == 1 {
						cat = "warning"
					}
					body = append(body, map[string]any{"start": map[string]any{"line": i + 1, "offset": 3}, "end": map[string]any{"line": i + 1, "offset": 4}, "text": fmt.Sprintf("problem %d", i), "code": 2322, "category": cat})
				}
				reply(map[string]any{"type": "response", "command": name, "success": true, "body": body})
			default:
				reply(nil)
			}
		case "textDocument/definition":
			if _, ok := opts["crashalways"]; ok {
				os.Exit(3)
			}
			if f := opts["crash"]; f != "" {
				if _, err := os.Stat(f); err != nil {
					_ = os.WriteFile(f, nil, 0o600)
					os.Exit(3)
				}
			}
			if _, ok := opts["hang"]; ok {
				continue
			}
			var p struct {
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(m.Params, &p)
			reply([]any{map[string]any{"uri": p.TextDocument.URI, "range": map[string]any{"start": map[string]any{"line": 2, "character": 4}, "end": map[string]any{"line": 2, "character": 9}}}})
		case "textDocument/references":
			if _, ok := opts["hang"]; ok {
				continue
			}
			if _, ok := opts["badframe"]; ok {
				outMu.Lock()
				_, _ = os.Stdout.WriteString("Content-Length: nope\r\n\r\n")
				outMu.Unlock()
				continue
			}
			var p struct {
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(m.Params, &p)
			loc := func(line int) any {
				return map[string]any{"uri": p.TextDocument.URI, "range": map[string]any{"start": map[string]any{"line": line, "character": 1}, "end": map[string]any{"line": line, "character": 3}}}
			}
			reply([]any{loc(2), loc(0), loc(1), loc(1)})
		}
	}
}

// diagMarkers acts on the markers of a text that ask the fake to misbehave; it
// reports true when no answer must be sent.
func diagMarkers(text string) bool {
	if strings.Contains(text, "CRASHDIAG") {
		os.Exit(3)
	}
	if strings.Contains(text, "SLOWDIAG") {
		time.Sleep(400 * time.Millisecond)
	}
	return strings.Contains(text, "HANGDIAG")
}

// diagCount is how many diagnostics the fake has for a text.
func diagCount(opts map[string]string, text string) int {
	if v, ok := opts["diag"]; ok {
		n, _ := strconv.Atoi(v)
		return n
	}
	if strings.Contains(text, "BAD") {
		return 1
	}
	return 0
}

// fakeEnv is what a test sets up: a pool whose starter runs the test binary.
type fakeEnv struct {
	t       *testing.T
	pool    *Pool
	dir     string // managed directory
	work    string // working directory
	optsStr string
	started int
	mu      sync.Mutex
	pids    []int
}

func newFakeEnv(t *testing.T, opts string, tweak func(*Config)) *fakeEnv {
	t.Helper()
	e := &fakeEnv{t: t, dir: t.TempDir(), work: t.TempDir()}
	e.optsStr = opts
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := Manifest{Version: 1}
	m.Go.Gopls, m.Go.Go = self, self
	m.TypeScript.Node, m.TypeScript.Server, m.TypeScript.Tsserver = self, self, self
	data, _ := json.Marshal(m)
	if err := os.WriteFile(e.dir+"/manifest.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Dir: e.dir, CageOK: func() (bool, string) { return true, "" },
		Start: func(spec StartSpec) (*Process, error) {
			cmd := exec.Command(self)
			e.mu.Lock()
			cmd.Env = []string{"FAKE_LSP=1", "FAKE_OPTS=" + e.optsStr}
			e.mu.Unlock()
			cmd.Dir = spec.Root
			p, err := StartProcess(cmd, nil)
			if err == nil {
				e.mu.Lock()
				e.started++
				e.pids = append(e.pids, p.PID)
				e.mu.Unlock()
			}
			return p, err
		},
		SweepEvery: 20 * time.Millisecond, CallTimeout: 10 * time.Second, InitTimeout: 10 * time.Second,
	}
	if tweak != nil {
		tweak(&cfg)
	}
	e.pool = NewPool(cfg)
	t.Cleanup(e.pool.Close)
	return e
}

func (e *fakeEnv) setOpts(o string) {
	e.mu.Lock()
	e.optsStr = o
	e.mu.Unlock()
}

func (e *fakeEnv) startedCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.started
}

// file writes a project file under the working directory and returns its path.
func (e *fakeEnv) file(rel, content string) string {
	e.t.Helper()
	p := e.work + "/" + rel
	if err := os.MkdirAll(p[:strings.LastIndexByte(p, '/')], 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *fakeEnv) in(path string, line int, symbol string) Input {
	return Input{WorkRoot: e.work, Path: path, Line: line, Symbol: symbol}
}

func alive(pid int) bool {
	return exec.Command("/bin/kill", "-0", strconv.Itoa(pid)).Run() == nil
}
