package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/cliexec"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// A fake Codex CLI (this test binary, run again) that asks for a write over
// the bridge the way codex 0.160.1 does - its own ids in _meta, another id on
// stdout, a rollout under CODEX_HOME - and then drops the call while its
// process and the MCP connection stay up. It is steered by files in its
// control directory: "call" makes it call, "drop" let go, "finish" end the turn.

const (
	fakeCodexThread = "01a20eca-707b-7600-b884-f8030a609f7f"
	fakeCodexCtlEnv = "AMADEUS_TEST_FAKE_CODEX_CTL"
)

// The ways the fake ends (or does not end) the held call; the file "mode".
const (
	fakeCodexTimeout   = "timeout"   // its own tool timeout: rollout and stdout report it
	fakeCodexTerminate = "terminate" // the model terminates the waiting cell: rollout only
	fakeCodexBusy      = "busy"      // other calls end, the held one only yields
	fakeCodexLate      = "late"      // timed out, but the rollout (file and all) is too late for the result
)

func TestFakeCodexProcess(t *testing.T) {
	ctl := os.Getenv(fakeCodexCtlEnv)
	if ctl == "" {
		t.Skip("helper process")
	}
	if err := fakeCodexTurn(ctl); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func fakeCodexTurn(ctl string) error {
	mode, err := os.ReadFile(filepath.Join(ctl, "mode"))
	if err != nil {
		return err
	}
	url, err := harnessMCPURL(os.Args)
	if err != nil {
		return err
	}
	dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions", "2026", "11", "24")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var file *os.File
	var unwritten []byte // until the file is there
	create := func() (err error) {
		if file, err = os.Create(filepath.Join(dir, "rollout-2026-11-24T00-00-00-"+fakeCodexThread+".jsonl")); err == nil {
			_, err = file.Write(unwritten)
		}
		return err
	}
	if string(mode) != fakeCodexLate {
		if err := create(); err != nil {
			return err
		}
	}
	rollout := func(typ string, payload map[string]any) {
		line, _ := json.Marshal(map[string]any{"timestamp": time.Now().UTC(), "type": typ, "payload": payload})
		line = append(line, '\n')
		if file == nil {
			unwritten = append(unwritten, line...)
			return
		}
		_, _ = file.Write(line)
	}
	ended := func(id, thread, status string) {
		rollout("event_msg", map[string]any{"type": "item_completed", "thread_id": thread,
			"item": map[string]any{"type": "McpToolCall", "id": id, "server": "amadeus", "tool": "Write", "status": status}})
	}
	// Until the test says so; past a minute the test is gone.
	await := func(name string) {
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(ctl, name)); err == nil {
				return
			}
		}
	}
	input := `{"path":"cli-approved.txt","content":"approved"}`
	fmt.Println(`{"type":"thread.started","thread_id":"` + fakeCodexThread + `"}`)
	await("call")
	fmt.Println(`{"type":"item.started","item":{"id":"item_7","type":"mcp_tool_call","server":"amadeus","tool":"Write","arguments":` + input + `}}`)
	// A call of a cell that yields; name is "held" or the late mode's "next".
	hold := func(name, cell, input string) {
		body := `{"jsonrpc":"2.0","id":"` + name + `","method":"tools/call","params":{"name":"Write","arguments":` + input +
			`,"_meta":{"callId":"exec-` + name + `","itemId":"ctc_` + name + `","threadId":"` + fakeCodexThread + `","progressToken":1}}}`
		go func() {
			req, _ := http.NewRequest(http.MethodPost, url, bytes.NewBufferString(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			authorizeFakeCLI(req)
			if res, err := http.DefaultClient.Do(req); err == nil {
				_, _ = io.Copy(io.Discard, res.Body)
			}
		}()
		rollout("response_item", map[string]any{"type": "custom_tool_call", "id": "ctc_" + name, "call_id": "call_" + name, "name": "exec", "input": "code"})
		rollout("response_item", map[string]any{"type": "custom_tool_call_output", "call_id": "call_" + name,
			"output": "Script running with cell ID " + cell + "\nWall time 1.0 seconds\nOutput:\n"})
	}
	terminate := func(name, cell string) {
		rollout("response_item", map[string]any{"type": "function_call", "call_id": "wait_" + name, "name": "wait", "arguments": `{"cell_id":"` + cell + `","terminate":true}`})
		rollout("response_item", map[string]any{"type": "function_call_output", "call_id": "wait_" + name, "output": "Script terminated\nWall time 0.0 seconds\nOutput:\n"})
	}
	hold("held", "3", input)
	await("drop")
	switch string(mode) {
	case fakeCodexTimeout:
		// stdout first: the gateway must still close the card before the result.
		fmt.Println(`{"type":"item.completed","item":{"id":"item_7","type":"mcp_tool_call","server":"amadeus","tool":"Write","error":{"message":"timed out awaiting tools/call after 10s"}}}`)
		time.Sleep(40 * time.Millisecond)
		ended("exec-held", fakeCodexThread, "failed")
	case fakeCodexTerminate:
		terminate("held", "3")
	case fakeCodexLate:
		fmt.Println(`{"type":"item.completed","item":{"id":"item_7","type":"mcp_tool_call","server":"amadeus","tool":"Write","error":{"message":"timed out awaiting tools/call after 10s"}}}`)
		ended("exec-held", fakeCodexThread, "failed")
		await("record")
		hold("next", "4", `{"path":"next.txt","content":"next"}`)
		await("next")
		// The held call's end in both ways, then the next call's cell: that
		// one's card closing shows the gateway has read the rest.
		terminate("held", "3")
		terminate("next", "4")
		if err := create(); err != nil {
			return err
		}
	case fakeCodexBusy:
		rollout("response_item", map[string]any{"type": "function_call", "call_id": "call_wait", "name": "wait", "arguments": `{"cell_id":"3","yield_time_ms":1000}`})
		rollout("response_item", map[string]any{"type": "function_call_output", "call_id": "call_wait", "output": "Script running with cell ID 3\nWall time 1.0 seconds\nOutput:\n"})
		// The held call's twin, and the held call's own id under another thread.
		ended("exec-twin", fakeCodexThread, "completed")
		ended("exec-held", "another-thread", "failed")
		fmt.Println(`{"type":"item.completed","item":{"id":"item_8","type":"mcp_tool_call","server":"amadeus","tool":"Write","result":{"content":[{"type":"text","text":"ok"}]}}}`)
	}
	await("finish")
	fmt.Println(`{"type":"item.completed","item":{"id":"item_9","type":"agent_message","text":"done"}}`)
	fmt.Println(`{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`)
	return nil
}

type fakeCodex struct {
	t       *testing.T
	ctl     string
	account accounts.Account
	base    string
}

func newFakeCodex(t *testing.T, mode, accountID string) *fakeCodex {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	ctl := t.TempDir()
	if err := os.WriteFile(filepath.Join(ctl, "mode"), []byte(mode), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "codex")
	body := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = exec ] || exit 1\n%s=%s exec %s -test.run '^TestFakeCodexProcess$' -- \"$@\"\n",
		fakeCodexCtlEnv, shellQuoteTest(ctl), shellQuoteTest(os.Args[0]))
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	f := &fakeCodex{t: t, ctl: ctl, base: t.TempDir(), account: accounts.Account{
		ID: accountID, Brand: "codex", Command: script, Active: true, ConfigEnv: "CODEX_HOME", ConfigPath: t.TempDir()}}
	if err := os.MkdirAll(filepath.Join(f.base, accountID), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, name := range []string{"call", "drop", "record", "next", "finish"} {
			f.signal(name)
		}
	})
	return f
}

func (f *fakeCodex) signal(name string) {
	if err := os.WriteFile(filepath.Join(f.ctl, name), nil, 0o600); err != nil {
		f.t.Error(err)
	}
}

type codexChat struct {
	h       http.Handler
	decoder *json.Decoder
	turnID  string
	workdir string
	asked   router.StreamEvent
}

// startCodexChat runs the fake in a main chat up to its approval card.
func startCodexChat(t *testing.T, codex *fakeCodex) *codexChat {
	t.Helper()
	pool := accounts.New()
	if err := pool.Add(codex.account); err != nil {
		t.Fatal(err)
	}
	r := router.New(pool, cliexec.New(codex.base), receipt.NewWriter(t.TempDir()), router.WithAccountsConfigBaseDir(codex.base))
	c := &codexChat{h: testChatStreamHandler(t, r), workdir: t.TempDir()}
	server := httptest.NewServer(c.h)
	t.Cleanup(server.Close)
	body, err := json.Marshal(chatStreamRequest{Brand: "codex", Prompt: "write the file", WorkDir: c.workdir})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/chat/stream", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	authorizeFakeCLI(req)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	if res.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(res.Body)
		t.Fatalf("chat status %d: %s", res.StatusCode, data)
	}
	c.turnID = res.Header.Get("X-Amadeus-Turn-Id")
	t.Cleanup(func() { doRequest(t, c.h, http.MethodPost, "/v1/chat/turns/"+c.turnID+"/cancel", "", nil) })
	c.decoder = json.NewDecoder(res.Body)
	for c.asked.Type != "approval_request" {
		event := nextChatEvent(t, c.decoder)
		if event.Type == "error" || event.Type == "done" {
			t.Fatalf("turn ended before asking: %+v", event)
		}
		if event.Type == "session" {
			codex.signal("call")
		}
		if event.Type == "tool_use" && event.CallID != "item_7" {
			t.Fatalf("stream call id = %q", event.CallID)
		}
		if event.Type == "approval_request" {
			c.asked = event
		}
	}
	if c.asked.CallID != "" {
		t.Fatalf("published approval call id = %q", c.asked.CallID)
	}
	return c
}

func (c *codexChat) decide(t *testing.T) int {
	t.Helper()
	return doRequest(t, c.h, http.MethodPost, "/v1/harness/approvals/"+c.asked.ApprovalID, `{"decision":"once"}`, nil).Code
}

func TestChatStream_DroppedCodexCallWithdrawsItsApproval(t *testing.T) {
	for _, mode := range []string{fakeCodexTimeout, fakeCodexTerminate} {
		t.Run(mode, func(t *testing.T) {
			codex := newFakeCodex(t, mode, "codex-1")
			chat := startCodexChat(t, codex)
			codex.signal("drop")
			// The process is still up ("finish" is not given): the card closes
			// now, before the call's result reaches the client.
			for {
				event := nextChatEvent(t, chat.decoder)
				if event.Type == "done" || event.Type == "error" || event.Type == "tool_result" {
					t.Fatalf("%s before the card was closed: %+v", event.Type, event)
				}
				if event.Type == string(sessionlog.ApprovalDecided) {
					if event.ApprovalID != chat.asked.ApprovalID || event.Decision != approvalCanceledDecision {
						t.Fatalf("closure = %+v", event)
					}
					break
				}
			}
			if code := chat.decide(t); code != http.StatusNotFound {
				t.Fatalf("late approval = %d", code)
			}
			codex.signal("finish")
			for {
				event := nextChatEvent(t, chat.decoder)
				if event.Type == "error" || event.Type == string(sessionlog.ApprovalDecided) {
					t.Fatalf("after the closure: %+v", event)
				}
				if event.Type == "done" {
					break
				}
			}
			if _, err := os.Stat(filepath.Join(chat.workdir, "cli-approved.txt")); !os.IsNotExist(err) {
				t.Fatalf("dropped write ran: %v", err)
			}
		})
	}
}

// The model is still waiting: a yield, another call ending and another
// thread's record leave the card open, and the approval runs the tool.
func TestChatStream_WaitingCodexCallKeepsItsApproval(t *testing.T) {
	codex := newFakeCodex(t, fakeCodexBusy, "codex-1")
	chat := startCodexChat(t, codex)
	codex.signal("drop")
	for {
		event := nextChatEvent(t, chat.decoder)
		if event.Type == string(sessionlog.ApprovalDecided) || event.Type == "done" || event.Type == "error" {
			t.Fatalf("card closed while the call waits: %+v", event)
		}
		if event.Type == "tool_result" {
			break
		}
	}
	time.Sleep(300 * time.Millisecond) // a few polls of the rollout
	if code := chat.decide(t); code != http.StatusOK {
		t.Fatalf("approval = %d", code)
	}
	if event := nextChatEvent(t, chat.decoder); event.Type != string(sessionlog.ApprovalDecided) || event.Decision != "once" {
		t.Fatalf("decision event = %+v", event)
	}
	path := filepath.Join(chat.workdir, "cli-approved.txt")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("approved write did not run")
		}
	}
	codex.signal("finish")
	for nextChatEvent(t, chat.decoder).Type != "done" {
	}
}

// The result went out before the rollout could tell whose it was: the records
// that come later do not withdraw that call, neither by itself nor by its cell,
// and its approval is decided as without the watch. A call asked after that
// still goes with its cell.
func TestChatStream_LateCodexRecordWithdrawsNothing(t *testing.T) {
	codex := newFakeCodex(t, fakeCodexLate, "codex-1")
	chat := startCodexChat(t, codex)
	codex.signal("drop")
	next := func(wanted string) router.StreamEvent {
		t.Helper()
		for {
			event := nextChatEvent(t, chat.decoder)
			if event.Type == wanted {
				return event
			}
			if event.Type == string(sessionlog.ApprovalDecided) || event.Type == "done" || event.Type == "error" {
				t.Fatalf("waiting for %s: %+v", wanted, event)
			}
		}
	}
	next("tool_result")
	codex.signal("record")
	asked := next("approval_request")
	codex.signal("next")
	if closed := next(string(sessionlog.ApprovalDecided)); closed.ApprovalID != asked.ApprovalID || closed.Decision != approvalCanceledDecision {
		t.Fatalf("closure = %+v, want the next call's", closed)
	}
	if code := chat.decide(t); code != http.StatusOK {
		t.Fatalf("late approval = %d", code)
	}
	if event := next(string(sessionlog.ApprovalDecided)); event.ApprovalID != chat.asked.ApprovalID || event.Decision != "once" {
		t.Fatalf("decision event = %+v", event)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(chat.workdir, "cli-approved.txt")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("approved write did not run")
		}
	}
	codex.signal("finish")
	next("done")
	if _, err := os.Stat(filepath.Join(chat.workdir, "next.txt")); !os.IsNotExist(err) {
		t.Fatalf("dropped write ran: %v", err)
	}
}

func TestQueuedCodexTurnWithdrawsADroppedCallOnce(t *testing.T) {
	for _, mode := range []string{fakeCodexTimeout, fakeCodexTerminate} {
		t.Run(mode, func(t *testing.T) {
			const accountID, agentID = "codex-drop-account", "codex-drop-agent"
			codex := newFakeCodex(t, mode, accountID)
			f := newHarnessFixture(t, "http://127.0.0.1:1")
			if err := f.deps.Engine.Accounts.Add(codex.account); err != nil {
				t.Fatal(err)
			}
			if err := f.deps.Engine.Agents.Add(agents.Agent{ID: agentID, Name: "drop", Brand: "codex", AccountID: accountID, Engine: agents.EngineBridge}); err != nil {
				t.Fatal(err)
			}
			f.deps.Router = router.New(f.deps.Engine.Accounts, cliexec.New(codex.base), receipt.NewWriter(t.TempDir()),
				router.WithAgents(f.deps.Engine.Agents), router.WithAccountsConfigBaseDir(codex.base))
			_, cancel, workerDone := queueCLIAcceptance(t, f, agentID, accountID, "drop")
			defer func() {
				codex.signal("finish")
				cancel()
				<-workerDone
			}()
			codex.signal("call")
			parked := waitForBrokerPending(t, f)
			codex.signal("drop")
			closed := func() (n int, payload map[string]string) {
				for _, event := range replayHarnessEvents(t, f, "cli-drop") {
					if event.Type == sessionlog.ApprovalDecided && event.ItemID == parked.ID {
						n++
						if err := json.Unmarshal(event.Payload, &payload); err != nil {
							t.Fatal(err)
						}
					}
				}
				return n, payload
			}
			for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				if n, payload := closed(); n == 1 {
					if payload["decision"] != approvalCanceledDecision || payload["reason"] != approvalWithdrawnReason {
						t.Fatalf("closure payload = %v", payload)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("dropped call's approval was not closed while the turn runs")
				}
			}
			if late := f.do(t, http.MethodPost, "/v1/harness/approvals/"+parked.ID, `{"decision":"once"}`); late.Code != http.StatusNotFound {
				t.Fatalf("late approval = %d: %s", late.Code, late.Body.String())
			}
			codex.signal("finish")
			waitForHarnessStatus(t, f, "cli-drop", "completed")
			if n, _ := closed(); n != 1 {
				t.Fatalf("approval closed %d times", n)
			}
			decidedAt, resultAt := -1, -1
			for i, event := range replayHarnessEvents(t, f, "cli-drop") {
				switch event.Type {
				case sessionlog.ApprovalDecided:
					decidedAt = i
				case sessionlog.ToolCompleted:
					resultAt = i
				}
			}
			if mode == fakeCodexTimeout && (resultAt < 0 || decidedAt > resultAt) {
				t.Fatalf("closure at %d, result at %d", decidedAt, resultAt)
			}
			if _, err := os.Stat(filepath.Join(f.workDir, "cli-approved.txt")); !os.IsNotExist(err) {
				t.Fatalf("dropped write ran: %v", err)
			}
		})
	}
}
