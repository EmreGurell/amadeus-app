package cliexec

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/router"
)

// TestFakeAntigravityServer is not a test: it is the `agy acp` stand-in the
// tests below start (this binary, through a script). It writes every request
// it gets to a log and answers a prompt with the scenario's own lines.
func TestFakeAntigravityServer(t *testing.T) {
	logPath := os.Getenv("FAKE_AGY_LOG")
	if logPath == "" {
		t.Skip("only run by the tests of this file")
	}
	log, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(3)
	}
	cwd, _ := os.Getwd()
	fmt.Fprintln(log, "ARGS", strings.Join(os.Args[1:], " "))
	fmt.Fprintln(log, "CWD", cwd)
	send := func(line string) { fmt.Println(line) }
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 64<<20)
	for in.Scan() {
		line := in.Text()
		fmt.Fprintln(log, line)
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Value string `json:"value"`
			} `json:"params"`
		}
		_ = json.Unmarshal([]byte(line), &m)
		reply := func(result string) { send(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":` + result + `}`) }
		switch m.Method {
		case "initialize":
			reply(`{"protocolVersion":1}`)
		case "session/new":
			reply(`{"sessionId":"s-1"}`)
		case "session/resume":
			reply(`{}`)
		case "session/set_mode":
			reply(`{}`)
			if data, _ := os.ReadFile(os.Getenv("FAKE_AGY_SCRIPT")); string(data) == "DEAF" {
				time.Sleep(time.Minute) // reads nothing more
			}
		case "session/set_config_option":
			if m.Params.Value == "yok" {
				send(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"error":{"code":-32602,"message":"Unknown model ID"}}`)
				continue
			}
			reply(`{}`)
		case "session/prompt":
			data, _ := os.ReadFile(os.Getenv("FAKE_AGY_SCRIPT"))
			for _, out := range strings.Split(strings.TrimSpace(string(data)), "\n") {
				switch {
				case out == "EXIT":
					fmt.Fprintln(os.Stderr, "panic: gone")
					os.Exit(2)
				case out == "HANG":
					continue
				case strings.HasPrefix(out, "U "):
					send(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-1","update":` + out[2:] + `}}`)
				case strings.HasPrefix(out, "R "):
					reply(out[2:])
				default:
					send(out)
				}
			}
		}
	}
	os.Exit(0)
}

type antigravityRig struct {
	executor *Executor
	account  accounts.Account
	base     string
	log      string
}

func newAntigravityRig(t *testing.T, script ...string) antigravityRig {
	t.Helper()
	dir := t.TempDir()
	rig := antigravityRig{base: filepath.Join(dir, "accounts"), log: filepath.Join(dir, "log")}
	if err := os.MkdirAll(filepath.Join(rig.base, "antigravity-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(dir, "script")
	if err := os.WriteFile(scriptPath, []byte(strings.Join(script, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := filepath.Join(dir, "agy")
	body := fmt.Sprintf("#!/bin/sh\nexport FAKE_AGY_LOG='%s' FAKE_AGY_SCRIPT='%s'\nexec '%s' -test.run='^TestFakeAntigravityServer$' -- \"$@\"\n", rig.log, scriptPath, self)
	if err := os.WriteFile(command, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	rig.executor = New(rig.base)
	rig.executor.Timeout = 30 * time.Second
	rig.account = accounts.Account{ID: "antigravity-1", Brand: "antigravity", Command: command, ConfigEnv: "AMADEUS_ANTIGRAVITY_DIR", Active: true}
	return rig
}

func (r antigravityRig) bridge(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(path, []byte(`{"mcpServers":{"amadeus":{"type":"http","url":"http://127.0.0.1:9","headers":{"Authorization":"Bearer T"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (r antigravityRig) requests(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(r.log)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func agyCollect(events *[]router.StreamEvent) func(router.StreamEvent) {
	return func(e router.StreamEvent) { *events = append(*events, e) }
}

func agyEvents(events []router.StreamEvent) string {
	var out []string
	for _, e := range events {
		out = append(out, e.Type)
	}
	return strings.Join(out, " ")
}

func TestAntigravityTurn(t *testing.T) {
	rig := newAntigravityRig(t,
		`{"jsonrpc":"2.0","id":"p1","method":"session/request_permission","params":{"options":[{"optionId":"yes","kind":"allow_once"},{"optionId":"always-no","kind":"reject_always"},{"optionId":"no","kind":"reject_once"}]}}`,
		`{"jsonrpc":"2.0","id":"p2","method":"fs/read_text_file","params":{"path":"/etc/passwd"}}`,
		`U {"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"dur"}}`,
		`U {"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Merhaba"}}`,
		`U {"sessionUpdate":"tool_call","toolCallId":"c1","title":"call_mcp_tool","status":"pending","rawInput":{"ServerName":"amadeus","ToolName":"Read","Arguments":{"file_path":"a"}}}`,
		`U {"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed","content":[{"type":"content","content":{"type":"text","text":"içerik"}}]}`,
		`U {"sessionUpdate":"tool_call","toolCallId":"c2","title":"amadeus/Bash","status":"pending"}`,
		`U {"sessionUpdate":"tool_call_update","toolCallId":"c2","status":"failed","rawInput":{"command":"ls"},"rawOutput":"yok"}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"başka","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"SIZINTI"}}}}`,
		`U {"sessionUpdate":"usage_update","used":1200,"size":100000}`,
		`R {"stopReason":"end_turn","usage":{"inputTokens":11,"outputTokens":7}}`,
	)
	workDir := t.TempDir()
	var events []router.StreamEvent
	result, err := rig.executor.RunStream(context.Background(), rig.account, "/logout", []string{"--model", "gemini-helium", "--effort", "low", "--mcp-config", rig.bridge(t)}, workDir, "", &agents.Agent{ID: "a", Name: "Ada", Brand: "antigravity"}, agyCollect(&events))
	if err != nil || result.ExitCode != 0 || result.ReportedFailure != "" {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	if got, want := agyEvents(events), "session thinking text tool_use tool_result tool_use tool_result done"; got != want {
		t.Fatalf("events = %s, want %s", got, want)
	}
	if events[0].CLISessionID != "s-1" || result.Stdout != "Merhaba" {
		t.Fatalf("session = %q stdout = %q", events[0].CLISessionID, result.Stdout)
	}
	if e := events[3]; e.Tool != "mcp__amadeus__Read" || string(e.Input) != `{"file_path":"a"}` || e.CallID != "c1" {
		t.Fatalf("lazy tool = %+v", e)
	}
	if e := events[4]; e.Output != "içerik" || e.IsError || e.CallID != "c1" {
		t.Fatalf("lazy result = %+v", e)
	}
	if e := events[5]; e.Tool != "mcp__amadeus__Bash" || string(e.Input) != `{"command":"ls"}` {
		t.Fatalf("eager tool = %+v", e)
	}
	if e := events[6]; !e.IsError || e.Output != "yok" {
		t.Fatalf("eager result = %+v", e)
	}
	if e := events[7]; e.CLISessionID != "s-1" || e.InputTokens != 11 || e.OutputTokens != 7 || e.ContextTokens != 1200 || e.ContextWindow != 100000 {
		t.Fatalf("done = %+v", e)
	}
	log := rig.requests(t)
	for _, want := range []string{
		`"optionId":"no"`,    // the permission was refused, once
		`"code":-32601`,      // no file service
		`"modeId":"default"`, // never the CLI's own auto mode
		`"value":"gemini-helium"`,
		`"value":"low"`,
		`Bearer T`,
		`"forceAllToolsEager":true`,
		`Ada`,
		`Kullanıcının mesajı:\n/logout`,
		"--include-default-customizations=false",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("request log lacks %q", want)
		}
	}
	if strings.Contains(log, `"optionId":"yes"`) {
		t.Error("a permission was granted")
	}
	if strings.Contains(log, "CWD "+workDir) || !strings.Contains(log, workDir) {
		t.Error("the CLI must not run in the project folder, and must be told where it is")
	}

	data, err := os.ReadFile(filepath.Join(rig.base, "antigravity-1", "antigravity-cli", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"command(*)", "write_file(*)", "read_url(*)", "execute_url(*)", "mcp(amadeus/*)"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("settings lack %q", want)
		}
	}
}

func TestAntigravityFailures(t *testing.T) {
	chunk := func(text string) string {
		encoded, _ := json.Marshal(text)
		return `U {"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":` + string(encoded) + `}}`
	}
	end := `R {"stopReason":"end_turn"}`
	run := func(t *testing.T, args []string, script ...string) ([]router.StreamEvent, router.Result) {
		rig := newAntigravityRig(t, script...)
		var events []router.StreamEvent
		result, err := rig.executor.RunStream(context.Background(), rig.account, "selam", args, "", "", nil, agyCollect(&events))
		if err != nil {
			t.Fatal(err)
		}
		return events, result
	}

	t.Run("licence report is an error, not an answer", func(t *testing.T) {
		events, result := run(t, nil, chunk("\n⚠ You do not have a valid license"), end)
		if agyEvents(events) != "session error" || !events[1].Terminal || events[1].Message != "You do not have a valid license" {
			t.Fatalf("events = %+v", events)
		}
		if result.ReportedFailure == "" || router.DefaultRateLimitDetector(result) {
			t.Fatalf("result = %+v", result)
		}
	})
	t.Run("a limit report is a usage limit", func(t *testing.T) {
		_, result := run(t, nil, chunk("\n⚠ You have exhausted your quota"), end)
		if !router.DefaultRateLimitDetector(result) {
			t.Fatalf("result = %+v", result)
		}
	})
	t.Run("the model's own warning sign stays an answer", func(t *testing.T) {
		events, result := run(t, nil, chunk("\n⚠ Dikkat: "), chunk("sil"), end)
		if agyEvents(events) != "session text text done" || result.Stdout != "\n⚠ Dikkat: sil" {
			t.Fatalf("events = %+v", events)
		}
	})
	t.Run("unknown model", func(t *testing.T) {
		events, result := run(t, []string{"--model", "yok"}, end)
		if len(events) != 1 || !events[0].Terminal || !strings.Contains(events[0].Message, "yok") || result.ReportedFailure == "" {
			t.Fatalf("events = %+v", events)
		}
	})
	t.Run("a server that dies fails like any CLI", func(t *testing.T) {
		events, result := run(t, nil, chunk("yarım"), "EXIT")
		if agyEvents(events) != "session text" || result.ExitCode == 0 || !strings.Contains(result.Stderr, "gone") {
			t.Fatalf("events = %+v result = %+v", events, result)
		}
	})
	t.Run("unknown argument", func(t *testing.T) {
		rig := newAntigravityRig(t, end)
		if _, err := rig.executor.RunStream(context.Background(), rig.account, "x", []string{"--dangerously-skip-permissions"}, "", "", nil, nil); err == nil {
			t.Fatal("accepted")
		}
	})
}

func TestAntigravityResumeAndBlockingRun(t *testing.T) {
	rig := newAntigravityRig(t,
		`U {"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"tamam"}}`,
		`R {"stopReason":"end_turn"}`)
	var events []router.StreamEvent
	if _, err := rig.executor.RunStream(context.Background(), rig.account, "x", nil, "", "s-1", nil, agyCollect(&events)); err != nil {
		t.Fatal(err)
	}
	if agyEvents(events) != "session text done" || events[2].CLISessionID != "s-1" {
		t.Fatalf("events = %+v", events)
	}
	if log := rig.requests(t); !strings.Contains(log, `session/resume`) || strings.Contains(log, `session/new`) {
		t.Fatal("the conversation was not resumed")
	}
	result, err := rig.executor.Run(context.Background(), rig.account, "x", nil, "", nil)
	if err != nil || result.Stdout != "tamam" || result.ExitCode != 0 {
		t.Fatalf("result = %+v err = %v", result, err)
	}
}

func TestAntigravityCancelTellsTheServer(t *testing.T) {
	rig := newAntigravityRig(t, `U {"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"başladım"}}`, "HANG")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := time.Now()
	_, err := rig.executor.RunStream(ctx, rig.account, "x", nil, "", "", nil, func(e router.StreamEvent) {
		if e.Type == "text" {
			cancel()
		}
	})
	if err == nil || time.Since(started) > 15*time.Second {
		t.Fatalf("err = %v after %s", err, time.Since(started))
	}
	if !strings.Contains(rig.requests(t), "session/cancel") {
		t.Fatal("the server was not told")
	}
}

// A server that stopped reading, and a picture larger than the pipe: the
// cancelled turn still ends, with its process.
func TestAntigravityCancelEndsABlockedWrite(t *testing.T) {
	rig := newAntigravityRig(t, "DEAF")
	picture := filepath.Join(t.TempDir(), "a.png")
	if err := os.WriteFile(picture, make([]byte, 4<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	started := time.Now()
	_, err := rig.executor.RunStreamWithAttachments(ctx, rig.account, "x", nil, "", "", nil,
		[]router.StreamAttachment{{Kind: "image", Name: "a.png", MIME: "image/png", Path: picture}}, nil, func(router.StreamEvent) {})
	if took := time.Since(started); err == nil || took < 3*time.Second || took > 20*time.Second {
		t.Fatalf("err = %v after %s", err, took)
	}
}

func TestAntigravityImage(t *testing.T) {
	rig := newAntigravityRig(t, `R {"stopReason":"end_turn"}`)
	path := filepath.Join(t.TempDir(), "a.png")
	if err := os.WriteFile(path, []byte("PNG"), 0o600); err != nil {
		t.Fatal(err)
	}
	image := router.StreamAttachment{Name: "a.png", Kind: "image", MIME: "image/png", Path: path}
	if _, err := rig.executor.RunStreamWithAttachments(context.Background(), rig.account, "bak", nil, "", "", nil, []router.StreamAttachment{image}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if log := rig.requests(t); !strings.Contains(log, `"data":"UE5H"`) || !strings.Contains(log, `"mimeType":"image/png"`) {
		t.Fatal("the image was not sent")
	}
	pdf := router.StreamAttachment{Name: "a.pdf", Kind: "pdf", Path: path}
	if _, err := rig.executor.RunStreamWithAttachments(context.Background(), rig.account, "bak", nil, "", "", nil, []router.StreamAttachment{pdf}, nil, nil); err == nil {
		t.Fatal("a PDF was accepted")
	}
}
