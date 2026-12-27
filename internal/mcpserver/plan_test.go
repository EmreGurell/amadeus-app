package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func planCallText(t *testing.T, resp map[string]any) (string, bool) {
	t.Helper()
	result := resp["result"].(map[string]any)
	content := result["content"].([]any)
	isError, _ := result["isError"].(bool)
	return content[0].(map[string]any)["text"].(string), isError
}

func planApprovalCall(tool string) string {
	input, _ := json.Marshal(map[string]any{"tool_name": tool, "input": map[string]any{"plan": "P"}, "tool_use_id": "toolu_1"})
	params, _ := json.Marshal(map[string]any{"name": PlanApprovalToolName, "arguments": json.RawMessage(input), "_meta": map[string]any{"claudecode/toolUseId": "toolu_1"}})
	return `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":` + string(params) + `}`
}

func TestPlanApprovalToolIsListedOnlyOnAPlanBridge(t *testing.T) {
	listed := func(s *Server) bool {
		resp := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		for _, tool := range resp["result"].(map[string]any)["tools"].([]any) {
			if tool.(map[string]any)["name"] == PlanApprovalToolName {
				return true
			}
		}
		return false
	}
	plain, _, _ := newTestServer(t)
	plan, _, _ := newTestServer(t, WithPlanMode(&PlanLock{}, func(context.Context, string, json.RawMessage) (PlanDecision, error) { return PlanDecision{}, nil }))
	if listed(plain) {
		t.Error("a bridge outside plan mode lists plan_approval")
	}
	if !listed(plan) {
		t.Error("a plan bridge does not list plan_approval")
	}
}

func TestPlanApprovalAllowsWithSetModeAndOpensTheLock(t *testing.T) {
	lock := &PlanLock{}
	var gotID string
	var gotInput string
	s, _, root := newTestServer(t, WithPlanMode(lock, func(_ context.Context, id string, input json.RawMessage) (PlanDecision, error) {
		gotID, gotInput = id, string(input)
		return PlanDecision{Approved: true, Mode: "acceptEdits"}, nil
	}))
	write := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"Write","arguments":{"path":"a.txt","content":"x"}}}`

	// Locked: a write is refused before it reaches the gate or the disk.
	if text, isError := planCallText(t, call(t, s, write)); !isError || !strings.Contains(text, "plan modunda") {
		t.Fatalf("locked write = %q (isError %v), want a plan-mode refusal", text, isError)
	}
	if _, err := os.Stat(filepath.Join(root, "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("a file was written while locked: %v", err)
	}
	// Reads are not held back.
	read := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"Read","arguments":{"path":"missing.txt"}}}`
	if text, _ := planCallText(t, call(t, s, read)); strings.Contains(text, "plan modunda") {
		t.Fatalf("Read was refused as a write: %q", text)
	}

	text, isError := planCallText(t, call(t, s, planApprovalCall("ExitPlanMode")))
	if isError {
		t.Fatalf("approval call failed: %s", text)
	}
	var reply struct {
		Behavior           string           `json:"behavior"`
		UpdatedInput       map[string]any   `json:"updatedInput"`
		UpdatedPermissions []map[string]any `json:"updatedPermissions"`
	}
	if err := json.Unmarshal([]byte(text), &reply); err != nil {
		t.Fatalf("reply is not JSON: %v (%s)", err, text)
	}
	if reply.Behavior != "allow" || reply.UpdatedInput["plan"] != "P" || len(reply.UpdatedPermissions) != 1 ||
		reply.UpdatedPermissions[0]["type"] != "setMode" || reply.UpdatedPermissions[0]["mode"] != "acceptEdits" ||
		reply.UpdatedPermissions[0]["destination"] != "session" {
		t.Fatalf("reply = %s", text)
	}
	if gotID != "toolu_1" || !strings.Contains(gotInput, `"plan":"P"`) {
		t.Fatalf("approver got id %q input %s", gotID, gotInput)
	}
	if lock.Locked() {
		t.Fatal("the lock is still closed after an approval")
	}
}

func TestPlanApprovalDefaultsTheModeToDefault(t *testing.T) {
	s, _, _ := newTestServer(t, WithPlanMode(&PlanLock{}, func(context.Context, string, json.RawMessage) (PlanDecision, error) {
		return PlanDecision{Approved: true}, nil
	}))
	text, _ := planCallText(t, call(t, s, planApprovalCall("ExitPlanMode")))
	if !strings.Contains(text, `"mode":"default"`) {
		t.Fatalf("reply = %s, want mode default", text)
	}
}

func TestPlanApprovalRejectionKeepsTheLockAndCarriesTheNote(t *testing.T) {
	lock := &PlanLock{}
	s, _, _ := newTestServer(t, WithPlanMode(lock, func(context.Context, string, json.RawMessage) (PlanDecision, error) {
		return PlanDecision{Message: "  adım 2'yi çıkar  "}, nil
	}))
	text, _ := planCallText(t, call(t, s, planApprovalCall("ExitPlanMode")))
	var reply struct{ Behavior, Message string }
	if err := json.Unmarshal([]byte(text), &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Behavior != "deny" || !strings.Contains(reply.Message, "adım 2'yi çıkar") || strings.Contains(reply.Message, "  adım") {
		t.Fatalf("reply = %s", text)
	}
	if !lock.Locked() {
		t.Fatal("a rejected plan opened the lock")
	}
}

// H7.1e item 4 on the bridge: Claude's plan approval goes through this tool,
// so the turn's limit is here too - the third ExitPlanMode after two
// rejections is denied without asking the person; a new turn's lock asks.
func TestPlanApprovalStopsAskingAfterTwoRejections(t *testing.T) {
	asked := 0
	approve := func(context.Context, string, json.RawMessage) (PlanDecision, error) {
		asked++
		return PlanDecision{Message: "kısalt"}, nil
	}
	lock := &PlanLock{}
	s, _, _ := newTestServer(t, WithPlanMode(lock, approve))
	deny := func(s *Server) string {
		t.Helper()
		text, _ := planCallText(t, call(t, s, planApprovalCall("ExitPlanMode")))
		var reply struct{ Behavior, Message string }
		if err := json.Unmarshal([]byte(text), &reply); err != nil || reply.Behavior != "deny" {
			t.Fatalf("reply %s (%v)", text, err)
		}
		return reply.Message
	}
	for i := range planRejectLimit {
		if msg := deny(s); !strings.Contains(msg, "reddetti") || !strings.Contains(msg, "kısalt") || asked != i+1 {
			t.Fatalf("rejection %d: %q, asked %d", i+1, msg, asked)
		}
	}
	msg := deny(s)
	if asked != planRejectLimit || !strings.Contains(msg, planRejectedTooOftenTR) || !strings.Contains(msg, "kısalt") || !lock.Locked() {
		t.Fatalf("third: %q, asked %d", msg, asked)
	}
	next, _, _ := newTestServer(t, WithPlanMode(&PlanLock{}, approve))
	if msg := deny(next); strings.Contains(msg, planRejectedTooOftenTR) || asked != planRejectLimit+1 {
		t.Fatalf("next turn: %q, asked %d", msg, asked)
	}
}

// H7.1e fix round 1, finding 4: the check of the turn's rejection count and the
// approval are one step per turn. Three requests at once (HTTP requests of the
// CLI's, concurrent) ask the person one after the other, each checking the
// count after the one before it was answered: two cards at most.
func TestPlanApprovalConcurrentRequestsAskAtMostTwice(t *testing.T) {
	var asked, inflight, maxInflight atomic.Int32
	release := make(chan struct{})
	approve := func(context.Context, string, json.RawMessage) (PlanDecision, error) {
		n := inflight.Add(1)
		for {
			m := maxInflight.Load()
			if n <= m || maxInflight.CompareAndSwap(m, n) {
				break
			}
		}
		asked.Add(1)
		<-release
		inflight.Add(-1)
		return PlanDecision{Message: "kısalt"}, nil
	}
	lock := &PlanLock{}
	s, _, _ := newTestServer(t, WithPlanMode(lock, approve))
	replies := make(chan string, 3)
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			replies <- string(s.Handle(context.Background(), []byte(planApprovalCall("ExitPlanMode"))))
		}()
	}
	for asked.Load() == 0 {
		runtime.Gosched()
	}
	// Every other request that could reach the approver has had its chance.
	for range 5000 {
		runtime.Gosched()
	}
	close(release)
	wg.Wait()
	close(replies)
	tooOften, rejected := 0, 0
	for r := range replies {
		switch {
		case strings.Contains(r, planRejectedTooOftenTR):
			tooOften++
		case strings.Contains(r, "reddetti"):
			rejected++
		default:
			t.Fatalf("reply %s", r)
		}
	}
	if asked.Load() != planRejectLimit || maxInflight.Load() != 1 || rejected != planRejectLimit || tooOften != 1 || !lock.Locked() {
		t.Fatalf("asked %d (at once %d), %d rejected, %d refused without a card", asked.Load(), maxInflight.Load(), rejected, tooOften)
	}
}

// A request waiting for the turn's plan question does not hold the lock's
// other users (Locked, the count, opening it): the turn's cancellation lets
// the waiter go, without a card and without counting a rejection.
func TestPlanApprovalWaiterIsReleasedByTheTurnsCancellation(t *testing.T) {
	var asked atomic.Int32
	release := make(chan struct{})
	lock := &PlanLock{}
	s, _, _ := newTestServer(t, WithPlanMode(lock, func(context.Context, string, json.RawMessage) (PlanDecision, error) {
		asked.Add(1)
		<-release
		return PlanDecision{Message: "kısalt"}, nil
	}))
	first := make(chan string, 1)
	go func() { first <- string(s.Handle(context.Background(), []byte(planApprovalCall("ExitPlanMode")))) }()
	for asked.Load() == 0 {
		runtime.Gosched()
	}
	ctx, cancel := context.WithCancel(context.Background())
	second := make(chan string, 1)
	go func() { second <- string(s.Handle(ctx, []byte(planApprovalCall("ExitPlanMode")))) }()
	for range 5000 {
		runtime.Gosched()
	}
	// The first card is out and the second request waits behind it.
	if !lock.Locked() {
		t.Fatal("lock open")
	}
	if n, _ := lock.rejections(); n != 0 {
		t.Fatalf("%d rejections", n)
	}
	cancel()
	if r := <-second; !strings.Contains(r, "deny") || !strings.Contains(r, "Plan onayı alınamadı") {
		t.Fatalf("cancelled waiter %s", r)
	}
	if asked.Load() != 1 {
		t.Fatalf("asked %d", asked.Load())
	}
	close(release)
	if r := <-first; !strings.Contains(r, "reddetti") {
		t.Fatalf("first %s", r)
	}
	if n, _ := lock.rejections(); n != 1 {
		t.Fatalf("%d rejections, want only the first's", n)
	}
}

func TestPlanApprovalRefusesOtherToolsAndFailedAsks(t *testing.T) {
	asked := false
	lock := &PlanLock{}
	s, _, _ := newTestServer(t, WithPlanMode(lock, func(context.Context, string, json.RawMessage) (PlanDecision, error) {
		asked = true
		return PlanDecision{}, errors.New("tur bitti")
	}))
	text, _ := planCallText(t, call(t, s, planApprovalCall("Bash")))
	if !strings.Contains(text, `"behavior":"deny"`) || asked {
		t.Fatalf("a non-plan permission question was not refused outright: %s (asked %v)", text, asked)
	}
	text, _ = planCallText(t, call(t, s, planApprovalCall("ExitPlanMode")))
	if !strings.Contains(text, `"behavior":"deny"`) || !strings.Contains(text, "tur bitti") || !lock.Locked() {
		t.Fatalf("a failed ask did not deny and stay locked: %s", text)
	}
}
