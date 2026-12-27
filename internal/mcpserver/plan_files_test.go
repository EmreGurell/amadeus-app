package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func planFileServer(t *testing.T, lock *PlanLock, approver PlanApprover) (*Server, string, string) {
	t.Helper()
	if !planFilesSupported {
		t.Skip("plan dosyaları bu platformda desteklenmiyor")
	}
	plans := filepath.Join(t.TempDir(), "config", "plans")
	files, err := NewPlanFiles(plans)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(files.Close)
	if approver == nil {
		approver = func(context.Context, string, json.RawMessage) (PlanDecision, error) { return PlanDecision{}, nil }
	}
	s, _, root := newTestServer(t, WithPlanMode(lock, approver), WithPlanFiles(files))
	return s, files.Dir(), root
}

func toolCall(t *testing.T, s *Server, name string, args map[string]any) (string, bool) {
	t.Helper()
	raw, _ := json.Marshal(args)
	params, _ := json.Marshal(map[string]any{"name": name, "arguments": json.RawMessage(raw)})
	return planCallText(t, call(t, s, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":`+string(params)+`}`))
}

func permissionAsk(t *testing.T, s *Server, tool string, input map[string]any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"tool_name": tool, "input": input, "tool_use_id": "toolu_2"})
	params, _ := json.Marshal(map[string]any{"name": PlanApprovalToolName, "arguments": json.RawMessage(raw)})
	text, _ := planCallText(t, call(t, s, `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":`+string(params)+`}`))
	var reply map[string]any
	if err := json.Unmarshal([]byte(text), &reply); err != nil {
		t.Fatalf("reply is not JSON: %v (%s)", err, text)
	}
	return reply
}

func TestPlanFileIsWritableWhileLockedAndNothingElseIs(t *testing.T) {
	s, plans, root := planFileServer(t, &PlanLock{}, nil)
	planPath := filepath.Join(plans, "my-plan.md")

	if text, isError := toolCall(t, s, "Write", map[string]any{"path": planPath, "content": "# Plan"}); isError {
		t.Fatalf("plan file write failed: %s", text)
	}
	if data, err := os.ReadFile(planPath); err != nil || string(data) != "# Plan" {
		t.Fatalf("plan file = %q, %v", data, err)
	}
	if text, isError := toolCall(t, s, "Edit", map[string]any{"path": planPath, "old_string": "# Plan", "new_string": "# Plan 2"}); isError {
		t.Fatalf("plan file edit failed: %s", text)
	}
	if data, _ := os.ReadFile(planPath); string(data) != "# Plan 2" {
		t.Fatalf("plan file after edit = %q", data)
	}

	outside := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(plans, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	linkedFile := filepath.Join(plans, "linked.md")
	if err := os.Symlink(filepath.Join(outside, "target.md"), linkedFile); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"escape":            filepath.Join(plans, "..", "evil.md"),
		"subdirectory":      filepath.Join(plans, "sub", "x.md"),
		"not markdown":      filepath.Join(plans, "x.txt"),
		"hidden":            filepath.Join(plans, ".x.md"),
		"workdir file":      filepath.Join(root, "a.md"),
		"through a link":    filepath.Join(link, "x.md"),
		"link to elsewhere": linkedFile,
		"relative escape":   "../evil.md",
		"empty":             "",
	} {
		text, isError := toolCall(t, s, "Write", map[string]any{"path": path, "content": "x"})
		if !isError {
			t.Errorf("%s: write = %q, want a refusal", name, text)
		}
	}
	for _, path := range []string{filepath.Join(plans, "..", "evil.md"), filepath.Join(outside, "x.md"), filepath.Join(outside, "target.md"), filepath.Join(root, "a.md"), filepath.Join(plans, "sub")} {
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s exists after refused writes", path)
		}
	}
	// Other tools stay shut.
	if text, isError := toolCall(t, s, "bash", map[string]any{"command": "echo hi"}); !isError || !strings.Contains(text, "plan modunda") {
		t.Errorf("bash = %q (isError %v)", text, isError)
	}
}

func TestPlanFileWriteGoesThroughTheGateOnceTheLockIsOpen(t *testing.T) {
	lock := &PlanLock{}
	s, plans, root := planFileServer(t, lock, nil)
	lock.Open()
	// Open lock: the ordinary registry takes over, with the workdir as boundary.
	if text, isError := toolCall(t, s, "Write", map[string]any{"path": filepath.Join(plans, "late.md"), "content": "x"}); !isError {
		t.Fatalf("write outside the workdir succeeded after approval: %s", text)
	}
	if text, isError := toolCall(t, s, "Write", map[string]any{"path": filepath.Join(root, "ok.txt"), "content": "x"}); isError {
		t.Fatalf("workdir write failed after approval: %s", text)
	}
}

func TestPlanPermissionAskAllowsOnlyPlanFileWrites(t *testing.T) {
	s, plans, _ := planFileServer(t, &PlanLock{}, nil)
	planPath := filepath.Join(plans, "p.md")

	reply := permissionAsk(t, s, MCPToolName("Write"), map[string]any{"path": planPath, "content": "x"})
	if reply["behavior"] != "allow" {
		t.Fatalf("plan file write = %v, want allow", reply)
	}
	if input, _ := reply["updatedInput"].(map[string]any); input["path"] != planPath {
		t.Fatalf("updatedInput = %v", reply["updatedInput"])
	}
	reply = permissionAsk(t, s, MCPToolName("Edit"), map[string]any{"path": planPath, "old_string": "a", "new_string": "b"})
	if reply["behavior"] != "allow" {
		t.Fatalf("plan file edit = %v, want allow", reply)
	}
	for name, ask := range map[string]struct {
		tool  string
		input map[string]any
	}{
		"escape":  {MCPToolName("Write"), map[string]any{"path": filepath.Join(plans, "..", "x.md")}},
		"bash":    {MCPToolName("bash"), map[string]any{"command": "ls"}},
		"no path": {MCPToolName("Write"), map[string]any{}},
	} {
		if reply := permissionAsk(t, s, ask.tool, ask.input); reply["behavior"] != "deny" {
			t.Errorf("%s = %v, want deny", name, reply)
		}
	}
}

func TestPlanFilesAreUnavailableWhereTheyCannotBeBounded(t *testing.T) {
	if planFilesSupported {
		t.Skip("bu platformda destekleniyor")
	}
	if _, err := NewPlanFiles(t.TempDir()); err == nil {
		t.Fatal("NewPlanFiles succeeded on an unsupported platform")
	}
}

func TestPlanPermissionAskWithoutPlanFilesStillDeniesWrites(t *testing.T) {
	s, _, _ := newTestServer(t, WithPlanMode(&PlanLock{}, func(context.Context, string, json.RawMessage) (PlanDecision, error) { return PlanDecision{}, nil }))
	reply := permissionAsk(t, s, MCPToolName("Write"), map[string]any{"path": "/tmp/p.md"})
	if reply["behavior"] != "deny" {
		t.Fatalf("reply = %v, want deny", reply)
	}
}

func TestExitPlanModeGetsThePlanFromTheFileWhenItsInputIsEmpty(t *testing.T) {
	var got json.RawMessage
	s, plans, _ := planFileServer(t, &PlanLock{}, func(_ context.Context, _ string, input json.RawMessage) (PlanDecision, error) {
		got = input
		return PlanDecision{Approved: true}, nil
	})
	planPath := filepath.Join(plans, "p.md")
	if _, isError := toolCall(t, s, "Write", map[string]any{"path": planPath, "content": "# Başlık\n- adım"}); isError {
		t.Fatal("plan write failed")
	}

	reply := permissionAsk(t, s, "ExitPlanMode", map[string]any{})
	if reply["behavior"] != "allow" {
		t.Fatalf("reply = %v", reply)
	}
	var seen map[string]any
	if err := json.Unmarshal(got, &seen); err != nil || seen["plan"] != "# Başlık\n- adım" {
		t.Fatalf("approver input = %s (%v)", got, err)
	}
	// The CLI is given back the input it sent, not the gateway's addition.
	if input, _ := reply["updatedInput"].(map[string]any); len(input) != 0 {
		t.Fatalf("updatedInput = %v, want the CLI's own empty input", input)
	}
}

func TestExitPlanModeKeepsAPlanTheCLISent(t *testing.T) {
	var got json.RawMessage
	s, plans, _ := planFileServer(t, &PlanLock{}, func(_ context.Context, _ string, input json.RawMessage) (PlanDecision, error) {
		got = input
		return PlanDecision{}, nil
	})
	if _, isError := toolCall(t, s, "Write", map[string]any{"path": filepath.Join(plans, "p.md"), "content": "FILE"}); isError {
		t.Fatal("plan write failed")
	}
	permissionAsk(t, s, "ExitPlanMode", map[string]any{"plan": "CLI", "planFilePath": filepath.Join(plans, "p.md")})
	if !strings.Contains(string(got), `"plan":"CLI"`) {
		t.Fatalf("approver input = %s, want the CLI's plan", got)
	}
}

func TestExitPlanModeReadsOnlyPlanFilesThisTurnWrote(t *testing.T) {
	var got json.RawMessage
	s, plans, root := planFileServer(t, &PlanLock{}, func(_ context.Context, _ string, input json.RawMessage) (PlanDecision, error) {
		got = input
		// No answer rather than a rejection: this test asks more often than
		// a turn's rejections allow (H7.1e, planRejectLimit).
		return PlanDecision{}, context.Canceled
	})
	secret := filepath.Join(root, "notes.md")
	old := filepath.Join(plans, "old-turn.md")
	for path, content := range map[string]string{secret: "PRIVATE", old: "OLD"} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, named := range []string{secret, old} {
		permissionAsk(t, s, "ExitPlanMode", map[string]any{"planFilePath": named})
		if strings.Contains(string(got), "PRIVATE") || strings.Contains(string(got), "OLD") {
			t.Fatalf("%s: read a file this turn did not write: %s", named, got)
		}
	}
	named := filepath.Join(plans, "named.md")
	last := filepath.Join(plans, "last.md")
	for _, w := range [][2]string{{named, "NAMED"}, {last, "LAST"}} {
		if _, isError := toolCall(t, s, "Write", map[string]any{"path": w[0], "content": w[1]}); isError {
			t.Fatal("plan write failed")
		}
	}
	permissionAsk(t, s, "ExitPlanMode", map[string]any{"planFilePath": named})
	if !strings.Contains(string(got), `"plan":"NAMED"`) {
		t.Fatalf("approver input = %s, want the named plan file", got)
	}
	permissionAsk(t, s, "ExitPlanMode", map[string]any{"planFilePath": old})
	if !strings.Contains(string(got), `"plan":"LAST"`) {
		t.Fatalf("approver input = %s, want the last written plan file", got)
	}
}

func planSourceServer(t *testing.T, fallback PlanTextFallback) (*Server, *json.RawMessage, string) {
	t.Helper()
	got := new(json.RawMessage)
	s, plans, _ := planFileServer(t, &PlanLock{}, func(_ context.Context, _ string, input json.RawMessage) (PlanDecision, error) {
		*got = input
		// No answer rather than a rejection: these tests ask more often than
		// a turn's rejections allow (H7.1e, planRejectLimit).
		return PlanDecision{}, context.Canceled
	})
	if fallback != nil {
		WithPlanTextFallback(fallback)(s)
	}
	return s, got, plans
}

func TestExitPlanModeFallsBackToTheTextBeforeTheCall(t *testing.T) {
	var asked string
	s, got, _ := planSourceServer(t, func(_ context.Context, id string) string { asked = id; return "  Planı metin olarak yazdım  " })
	reply := permissionAsk(t, s, "ExitPlanMode", map[string]any{})
	if asked != "toolu_2" || !strings.Contains(string(*got), `"plan":"Planı metin olarak yazdım"`) {
		t.Fatalf("asked %q, approver input %s", asked, *got)
	}
	if input, _ := reply["updatedInput"].(map[string]any); len(input) != 0 {
		t.Fatalf("updatedInput = %v, want the CLI's own empty input", input)
	}
}

func TestExitPlanModePlanSourceOrder(t *testing.T) {
	calls := 0
	text := func(context.Context, string) string { calls++; return "TEXT" }
	s, got, plans := planSourceServer(t, text)

	// The CLI's own plan wins, and nothing else is consulted.
	permissionAsk(t, s, "ExitPlanMode", map[string]any{"plan": "CLI"})
	if !strings.Contains(string(*got), `"plan":"CLI"`) || calls != 0 {
		t.Fatalf("input %s, fallback calls %d", *got, calls)
	}
	// With no plan file written the text is used.
	permissionAsk(t, s, "ExitPlanMode", map[string]any{})
	if !strings.Contains(string(*got), `"plan":"TEXT"`) || calls != 1 {
		t.Fatalf("input %s, fallback calls %d", *got, calls)
	}
	// A plan file of this turn beats the text.
	if _, isError := toolCall(t, s, "Write", map[string]any{"path": filepath.Join(plans, "p.md"), "content": "FILE"}); isError {
		t.Fatal("plan write failed")
	}
	permissionAsk(t, s, "ExitPlanMode", map[string]any{})
	if !strings.Contains(string(*got), `"plan":"FILE"`) || calls != 1 {
		t.Fatalf("input %s, fallback calls %d", *got, calls)
	}
}

func TestExitPlanModeWithNoPlanAnywhereStaysEmpty(t *testing.T) {
	s, got, _ := planSourceServer(t, func(context.Context, string) string { return "  \n " })
	permissionAsk(t, s, "ExitPlanMode", map[string]any{})
	if string(*got) != "{}" {
		t.Fatalf("approver input = %s, want {}", *got)
	}
}

func TestPlanFileRefusesLinksToOtherFiles(t *testing.T) {
	var got json.RawMessage
	s, plans, root := planFileServer(t, &PlanLock{}, func(_ context.Context, _ string, input json.RawMessage) (PlanDecision, error) {
		got = input
		return PlanDecision{}, nil
	})
	outside := filepath.Join(root, "outside.txt")
	if err := os.WriteFile(outside, []byte("PRIVATE"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(plans, "hard.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plans, ".hidden.md"), []byte("HIDDEN"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(plans, ".hidden.md"), filepath.Join(plans, "alias.md")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"hard.md", "alias.md"} {
		path := filepath.Join(plans, name)
		if text, isError := toolCall(t, s, "Write", map[string]any{"path": path, "content": "OVERWRITTEN"}); !isError {
			t.Errorf("%s: write succeeded: %s", name, text)
		}
		if text, isError := toolCall(t, s, "Edit", map[string]any{"path": path, "old_string": "PRIVATE", "new_string": "X"}); !isError {
			t.Errorf("%s: edit succeeded: %s", name, text)
		}
		permissionAsk(t, s, "ExitPlanMode", map[string]any{"planFilePath": path})
		if strings.Contains(string(got), "PRIVATE") || strings.Contains(string(got), "HIDDEN") {
			t.Errorf("%s: the card got the linked file: %s", name, got)
		}
	}
	if data, _ := os.ReadFile(outside); string(data) != "PRIVATE" {
		t.Errorf("the hard-linked file was changed: %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(plans, ".hidden.md")); string(data) != "HIDDEN" {
		t.Errorf("the hidden file was changed: %q", data)
	}
}

func TestPlanFileSwappedForALinkAfterTheWriteIsNotRead(t *testing.T) {
	var got json.RawMessage
	s, plans, root := planFileServer(t, &PlanLock{}, func(_ context.Context, _ string, input json.RawMessage) (PlanDecision, error) {
		got = input
		return PlanDecision{}, nil
	})
	path := filepath.Join(plans, "p.md")
	if _, isError := toolCall(t, s, "Write", map[string]any{"path": path, "content": "PLAN"}); isError {
		t.Fatal("plan write failed")
	}
	outside := filepath.Join(root, "outside.txt")
	if err := os.WriteFile(outside, []byte("PRIVATE"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	permissionAsk(t, s, "ExitPlanMode", map[string]any{})
	if strings.Contains(string(got), "PRIVATE") {
		t.Fatalf("the card got a file outside plans: %s", got)
	}
	if text, isError := toolCall(t, s, "Write", map[string]any{"path": path, "content": "X"}); !isError {
		t.Fatalf("write through the swapped link succeeded: %s", text)
	}
	if data, _ := os.ReadFile(outside); string(data) != "PRIVATE" {
		t.Fatalf("outside file = %q", data)
	}
}
