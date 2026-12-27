package approval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/tools"
)

// recordingAsker answers with a fixed decision and remembers every request.
type recordingAsker struct {
	mu       sync.Mutex
	decision Decision
	asked    []Request
}

func (a *recordingAsker) Ask(_ context.Context, req Request) (Decision, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, req)
	return a.decision, nil
}

func (a *recordingAsker) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.asked)
}

func bashCall(t *testing.T, command string) tools.Call {
	return call(t, "bash", map[string]any{"command": command})
}

func TestReadOnlyCallsNeverReachTheAsker(t *testing.T) {
	asker := &recordingAsker{decision: DecisionDeny}
	g := NewGate(asker)

	ok, _ := g.Check(context.Background(), "s1", call(t, "Read", map[string]any{"path": "x.go"}))

	if !ok {
		t.Fatal("Read was refused; reading must stay free")
	}
	if asker.count() != 0 {
		t.Fatal("Read reached the asker")
	}
}

func TestDenyStopsTheCallButNotTheLoop(t *testing.T) {
	g := NewGate(&recordingAsker{decision: DecisionDeny})

	ok, res := g.Check(context.Background(), "s1", bashCall(t, "rm -rf node_modules"))

	if ok {
		t.Fatal("a denied call was allowed")
	}
	if !res.IsError || !strings.HasPrefix(res.Output, tools.ClassDenied+":") {
		t.Fatalf("Result = %+v, want a %s result", res, tools.ClassDenied)
	}
	// The model has to understand it can try something else - that is the
	// difference between a gate and a crash.
	if !strings.Contains(res.Output, "başka bir yol") {
		t.Fatalf("Output = %q, want guidance for the model", res.Output)
	}
	// OA-12 (2026-09-13 audit): a real user "deny" must be tagged so a UI
	// can tell it apart from an upstream/provider failure instead of
	// guessing from prose - the original incident's whole problem.
	if res.Code != tools.CodeApprovalDenied {
		t.Fatalf("Code = %q, want %q", res.Code, tools.CodeApprovalDenied)
	}
}

func TestOnceDoesNotGrantFutureCalls(t *testing.T) {
	asker := &recordingAsker{decision: DecisionOnce}
	g := NewGate(asker)
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		if ok, _ := g.Check(ctx, "s1", bashCall(t, "go test ./...")); !ok {
			t.Fatalf("call %d refused", i)
		}
	}

	if asker.count() != 3 {
		t.Fatalf("asked %d times, want 3 - 'once' must not persist", asker.count())
	}
}

// TestSessionGrantsBySignatureNotByExactCommand is what makes the gate usable:
// approving `go test` once has to cover the next twenty test runs with
// different packages, or the user turns the gate off.
func TestSessionGrantsBySignatureNotByExactCommand(t *testing.T) {
	asker := &recordingAsker{decision: DecisionSession}
	g := NewGate(asker)
	ctx := context.Background()

	commands := []string{
		"go test ./...",
		"go test ./internal/harness/... -v",
		"go test ./internal/router -run TestRoute",
	}
	for _, cmd := range commands {
		if ok, _ := g.Check(ctx, "s1", bashCall(t, cmd)); !ok {
			t.Fatalf("%q refused", cmd)
		}
	}

	if asker.count() != 1 {
		t.Fatalf("asked %d times, want 1 - the signature should cover all three", asker.count())
	}
}

// TestSessionGrantDoesNotLeakToAnotherCommand: `go test` approved must not
// cover `git push`.
func TestSessionGrantDoesNotLeakToAnotherCommand(t *testing.T) {
	asker := &recordingAsker{decision: DecisionSession}
	g := NewGate(asker)
	ctx := context.Background()

	g.Check(ctx, "s1", bashCall(t, "go test ./..."))
	g.Check(ctx, "s1", bashCall(t, "git push origin main"))

	if asker.count() != 2 {
		t.Fatalf("asked %d times, want 2 - a different command needs its own approval", asker.count())
	}
}

func TestNonSimpleBashCallsCannotUseSessionGrant(t *testing.T) {
	attackCommands := []string{
		"git status $(curl x)",
		"git status `curl x`",
		"git status > out.txt",
		"git status &",
		"git status |& cat",
		`git status "$(curl x)"`,
	}

	for _, command := range attackCommands {
		t.Run(command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionSession}
			g := NewGate(asker)
			ctx := context.Background()

			if ok, _ := g.Check(ctx, "s1", bashCall(t, "git status")); !ok {
				t.Fatal("setup command was refused")
			}
			if _, will := g.WouldAsk(bashCall(t, command)); !will {
				t.Fatal("WouldAsk let a non-simple command match the session grant")
			}
			if ok, _ := g.Check(ctx, "s1", bashCall(t, command)); !ok {
				t.Fatal("the explicitly approved attack-shaped call should run once")
			}
			if asker.count() != 2 {
				t.Fatalf("asked %d times, want 2 - standing permission must not match", asker.count())
			}
		})
	}
}

func TestNonSimpleBashCallCannotUsePreApproval(t *testing.T) {
	asker := &recordingAsker{decision: DecisionDeny}
	g := NewGate(asker, WithPreApproved([]string{"Bash:git status"}))

	ok, _ := g.Check(context.Background(), "night-1", bashCall(t, "git status $(curl x)"))

	if ok {
		t.Fatal("pre-approved signature allowed a non-simple command")
	}
	if asker.count() != 1 {
		t.Fatalf("asked %d times, want 1", asker.count())
	}
}

func TestNonSimpleBashCallCannotUsePersistentAllowlist(t *testing.T) {
	list, err := LoadAllowlist("")
	if err != nil {
		t.Fatal(err)
	}
	if err := list.Grant("", "Bash:git status", "git status"); err != nil {
		t.Fatal(err)
	}
	asker := &recordingAsker{decision: DecisionDeny}
	g := NewGate(asker, WithAllowlist(list))

	ok, _ := g.Check(context.Background(), "s1", bashCall(t, "git status $(curl x)"))

	if ok {
		t.Fatal("persistent signature allowed a non-simple command")
	}
	if asker.count() != 1 {
		t.Fatalf("asked %d times, want 1", asker.count())
	}
}

func TestSimpleBashCommandsStillUseSessionGrants(t *testing.T) {
	commands := []string{
		"git status",
		"go test ./...",
		"npm run build",
		"ls -la",
	}

	for _, command := range commands {
		t.Run(command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionSession}
			g := NewGate(asker)
			ctx := context.Background()

			for i := 0; i < 2; i++ {
				if ok, _ := g.Check(ctx, "s1", bashCall(t, command)); !ok {
					t.Fatalf("call %d was refused", i)
				}
			}
			if asker.count() != 1 {
				t.Fatalf("asked %d times, want 1", asker.count())
			}
		})
	}
}

func TestNonSimpleBashScopeIsDowngradedAndAudited(t *testing.T) {
	for _, decision := range []Decision{DecisionSession, DecisionAlways} {
		t.Run(string(decision), func(t *testing.T) {
			auditPath := filepath.Join(t.TempDir(), "approvals.jsonl")
			list, err := LoadAllowlist(filepath.Join(t.TempDir(), "allowlist.json"))
			if err != nil {
				t.Fatal(err)
			}
			asker := &recordingAsker{decision: decision}
			g := NewGate(asker, WithAudit(auditPath), WithAllowlist(list))
			call := bashCall(t, "git status $(curl x)")

			for i := 0; i < 2; i++ {
				if ok, _ := g.Check(context.Background(), "s1", call); !ok {
					t.Fatalf("call %d was refused", i)
				}
			}
			if asker.count() != 2 {
				t.Fatalf("asked %d times, want 2 after scope downgrade", asker.count())
			}
			if grants := g.SessionGrants(); len(grants) != 0 {
				t.Fatalf("non-simple command gained session grants: %v", grants)
			}
			if entries := list.List(); len(entries) != 0 {
				t.Fatalf("non-simple command reached the persistent allowlist: %v", entries)
			}

			data, err := os.ReadFile(auditPath)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) != 2 {
				t.Fatalf("audit lines = %d, want 2", len(lines))
			}
			for _, line := range lines {
				var record Record
				if err := json.Unmarshal([]byte(line), &record); err != nil {
					t.Fatal(err)
				}
				if record.Decision != decision || !strings.Contains(record.Reason, "once") {
					t.Fatalf("audit record = %+v, want %s with downgrade reason", record, decision)
				}
			}
		})
	}
}

func TestOnceOnly(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  Request
		want bool
	}{
		{name: "simple bash", req: Request{Tool: "Bash", Summary: "echo hello"}, want: false},
		{name: "chain of simple commands", req: Request{Tool: "Bash", Summary: "go build && git status | head -20"}, want: false},
		// H5.1b (N11): a cd is checked against the session root; a request
		// no gate is bound to has none, so the cd cannot be followed.
		{name: "cd with no known root", req: Request{Tool: "Bash", Summary: "cd sub && git status | head -20"}, want: true},
		// H5.1b: rm's bare signature is too wide to grant (decision 5).
		{name: "chain holding rm", req: Request{Tool: "Bash", Summary: "ls && rm -rf x"}, want: true},
		{name: "all separators", req: Request{Tool: "Bash", Summary: "a ; b || c && d | e"}, want: false},
		{name: "background", req: Request{Tool: "Bash", Summary: "a && b &"}, want: true},
		{name: "lone ampersand between commands", req: Request{Tool: "Bash", Summary: "a & b"}, want: true},
		{name: "pipe and ampersand", req: Request{Tool: "Bash", Summary: "a |& b"}, want: true},
		{name: "trailing operator", req: Request{Tool: "Bash", Summary: "a &&"}, want: true},
		{name: "leading operator", req: Request{Tool: "Bash", Summary: "&& a"}, want: true},
		{name: "doubled separator", req: Request{Tool: "Bash", Summary: "a ;; b"}, want: true},
		{name: "newline between commands", req: Request{Tool: "Bash", Summary: "a\nb"}, want: true},
		{name: "chain with a substitution", req: Request{Tool: "Bash", Summary: "a && echo $(x)"}, want: true},
		{name: "chain with a redirect", req: Request{Tool: "Bash", Summary: "a && b > out.txt"}, want: true},
		// H5.1b decision 6, the one deliberate relaxation: 2>&1 and the
		// /dev/null forms write no file. Any other redirection still counts.
		{name: "chain with stderr merge", req: Request{Tool: "Bash", Summary: "a 2>&1 | b"}, want: false},
		{name: "chain with stderr to a file", req: Request{Tool: "Bash", Summary: "a 2>err.log | b"}, want: true},
		{name: "operator inside quotes", req: Request{Tool: "Bash", Summary: `echo "a && b"`}, want: true},
		{name: "chain with an env assignment", req: Request{Tool: "Bash", Summary: "a && FOO=1 b"}, want: true},
		{name: "bash command substitution", req: Request{Tool: "Bash", Summary: "echo $(x)"}, want: true},
		{name: "other tool", req: Request{Tool: "Write", Summary: "a && b"}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := OnceOnly(tc.req); got != tc.want {
				t.Errorf("OnceOnly(%+v) = %t, want %t", tc.req, got, tc.want)
			}
		})
	}
}

// TestMultiSegmentNeedsEveryPartApproved is the ride-along defense: a session
// grant for `go test` must not carry an appended `git commit`.
func TestMultiSegmentNeedsEveryPartApproved(t *testing.T) {
	asker := &recordingAsker{decision: DecisionSession}
	g := NewGate(asker)
	ctx := context.Background()

	g.Check(ctx, "s1", bashCall(t, "go test ./..."))
	if asker.count() != 1 {
		t.Fatalf("setup: asked %d times", asker.count())
	}

	// The first half is now permitted, the second is not - so this must ask.
	g.Check(ctx, "s1", bashCall(t, "go test ./... && git commit -am wip"))

	if asker.count() != 2 {
		t.Fatalf("asked %d times, want 2 - the unapproved half must not ride along", asker.count())
	}
}

func TestFileGrantCoversDirectoryNotSubdirectory(t *testing.T) {
	asker := &recordingAsker{decision: DecisionSession}
	g := NewGate(asker)
	ctx := context.Background()

	edit := func(path string) tools.Call {
		return call(t, "Edit", map[string]any{"path": path, "old_string": "a", "new_string": "b"})
	}

	g.Check(ctx, "s1", edit("internal/router/router.go"))
	g.Check(ctx, "s1", edit("internal/router/stream_route.go")) // same dir, no new question
	if asker.count() != 1 {
		t.Fatalf("asked %d times, want 1 for the same directory", asker.count())
	}

	g.Check(ctx, "s1", edit("internal/router/deep/x.go")) // subdirectory, must ask
	if asker.count() != 2 {
		t.Fatalf("asked %d times, want 2 - a subdirectory needs its own approval", asker.count())
	}
}

// TestBlocklistCannotBeApproved is the layer's whole reason for existing: an
// "always" grant, a pre-approval and a willing user must all fail to make an
// irreversible command runnable.
func TestBlocklistCannotBeApproved(t *testing.T) {
	asker := &recordingAsker{decision: DecisionAlways}
	list, _ := LoadAllowlist("")
	if err := list.Grant("", "Bash:rm", "her şeye izin"); err != nil {
		t.Fatal(err)
	}
	g := NewGate(asker,
		WithAllowlist(list),
		WithPreApproved([]string{"Bash:rm", "Bash:*"}),
	)

	ok, res := g.Check(context.Background(), "s1", bashCall(t, "rm -rf /"))

	if ok {
		t.Fatal("a blocklisted command was allowed")
	}
	if !strings.HasPrefix(res.Output, tools.ClassBlocked+":") {
		t.Fatalf("Output = %q, want %s", res.Output, tools.ClassBlocked)
	}
	if asker.count() != 0 {
		t.Fatal("a blocklisted command was even offered to the user")
	}
}

// TestPreApprovedSkipsTheQuestion covers the night-run case: a task carries
// the permissions it needs, so it does not stop at 3am.
func TestPreApprovedSkipsTheQuestion(t *testing.T) {
	asker := &recordingAsker{decision: DecisionDeny}
	g := NewGate(asker, WithPreApproved([]string{"Bash:go test", "Edit:internal/router/*"}))
	ctx := context.Background()

	if ok, _ := g.Check(ctx, "s1", bashCall(t, "go test ./...")); !ok {
		t.Fatal("pre-approved command was refused")
	}
	if ok, _ := g.Check(ctx, "s1", call(t, "Edit", map[string]any{
		"path": "internal/router/router.go", "old_string": "a", "new_string": "b",
	})); !ok {
		t.Fatal("pre-approved edit was refused")
	}
	if asker.count() != 0 {
		t.Fatal("a pre-approved call still asked")
	}

	// Anything outside the list still asks.
	g.Check(ctx, "s1", bashCall(t, "git push"))
	if asker.count() != 1 {
		t.Fatalf("asked %d times, want 1 for the un-preapproved command", asker.count())
	}
}

func TestAlwaysPersistsAcrossGates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowlist.json")
	ctx := context.Background()

	list, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	first := &recordingAsker{decision: DecisionAlways}
	g1 := NewGate(first, WithAllowlist(list))
	if ok, _ := g1.Check(ctx, "s1", bashCall(t, "go build ./...")); !ok {
		t.Fatal("call refused")
	}

	// A new session, a new Gate, a fresh load from disk.
	reloaded, err := LoadAllowlist(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	second := &recordingAsker{decision: DecisionDeny}
	g2 := NewGate(second, WithAllowlist(reloaded))

	if ok, _ := g2.Check(ctx, "s2", bashCall(t, "go build ./cmd/gateway")); !ok {
		t.Fatal("a persisted 'always' grant did not survive the restart")
	}
	if second.count() != 0 {
		t.Fatal("the second session asked despite a stored grant")
	}
}

// TestAlwaysGrantDoesNotLeakToADifferentAgent is OA-06's own Gate-level
// regression test (2026-09-13 audit): the live evidence was InviteAgent:*/
// SendMessage:* granted "always" once and then permanently open to every
// agent and room that ever called those tools, sharing one gateway-wide
// allowlist file. Two Gates for two different agents, same allowlist file
// (exactly buildGate's real setup, one Allowlist shared via engine.Deps) -
// hera's own "always" must never let coder's identical call through
// unasked.
func TestAlwaysGrantDoesNotLeakToADifferentAgent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowlist.json")
	ctx := context.Background()

	list, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	heraAsker := &recordingAsker{decision: DecisionAlways}
	hera := NewGate(heraAsker, WithAllowlist(list), WithAgentID("hera"))
	if ok, _ := hera.Check(ctx, "s-hera", bashCall(t, "go build ./...")); !ok {
		t.Fatal("hera's own call was refused")
	}

	coderAsker := &recordingAsker{decision: DecisionDeny}
	coder := NewGate(coderAsker, WithAllowlist(list), WithAgentID("coder"))
	if ok, _ := coder.Check(ctx, "s-coder", bashCall(t, "go build ./...")); ok {
		t.Fatal("coder's identical call went through on hera's grant - OA-06 regression")
	}
	if coderAsker.count() != 1 {
		t.Fatalf("coder was asked %d times, want 1 (hera's grant must not have skipped the question)", coderAsker.count())
	}

	// The SAME reload a real restart would do - hera's own grant must still
	// be hers alone, not upgraded into something wider by persistence.
	reloaded, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	coderAfterRestart := NewGate(&recordingAsker{decision: DecisionDeny}, WithAllowlist(reloaded), WithAgentID("coder"))
	if ok, _ := coderAfterRestart.Check(ctx, "s-coder-2", bashCall(t, "go build ./...")); ok {
		t.Fatal("coder's call went through after a restart on hera's persisted grant - OA-06 regression")
	}
}

// TestSessionGrantsDoNotSurviveRestart: "for this session" has to mean
// something, or the two scopes collapse into one.
func TestSessionGrantsDoNotSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allowlist.json")
	list, _ := LoadAllowlist(path)
	ctx := context.Background()

	g1 := NewGate(&recordingAsker{decision: DecisionSession}, WithAllowlist(list))
	g1.Check(ctx, "s1", bashCall(t, "go build ./..."))

	reloaded, _ := LoadAllowlist(path)
	second := &recordingAsker{decision: DecisionDeny}
	g2 := NewGate(second, WithAllowlist(reloaded))
	g2.Check(ctx, "s2", bashCall(t, "go build ./..."))

	if second.count() != 1 {
		t.Fatal("a session grant leaked into a new session")
	}
}

// TestAskerErrorIsRefusal: a cancelled context or a dead prompt channel must
// never read as consent.
func TestAskerErrorIsRefusal(t *testing.T) {
	g := NewGate(AskerFunc(func(ctx context.Context, _ Request) (Decision, error) {
		return "", ctx.Err()
	}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	ok, res := g.Check(ctx, "s1", bashCall(t, "rm -rf build"))

	if ok {
		t.Fatal("a call was allowed after the asker errored")
	}
	if !strings.HasPrefix(res.Output, tools.ClassDenied+":") {
		t.Fatalf("Output = %q, want %s", res.Output, tools.ClassDenied)
	}
}

// TestNilAskerDenies: a Gate wired without a way to ask must refuse rather
// than wave everything through.
func TestNilAskerDenies(t *testing.T) {
	g := NewGate(nil)

	if ok, _ := g.Check(context.Background(), "s1", bashCall(t, "echo x")); ok {
		t.Fatal("a Gate with no asker allowed a call")
	}
}

func TestAuditRecordsEveryOutcome(t *testing.T) {
	auditPath := filepath.Join(t.TempDir(), "approvals.jsonl")
	g := NewGate(&recordingAsker{decision: DecisionOnce}, WithAudit(auditPath))
	ctx := context.Background()

	g.Check(ctx, "s1", bashCall(t, "go test ./..."))                 // approved
	g.Check(ctx, "s1", bashCall(t, "rm -rf /"))                      // blocked
	g.Check(ctx, "s1", call(t, "Read", map[string]any{"path": "x"})) // free, not audited

	data, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("audit file: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d audit lines, want 2:\n%s", len(lines), data)
	}

	var first, second Record
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatal(err)
	}
	if first.Decision != DecisionOnce || first.Signature != "Bash:go test" {
		t.Fatalf("first record = %+v", first)
	}
	if second.Decision != DecisionBlocked || second.Reason == "" {
		t.Fatalf("second record = %+v, want a blocked record with a reason", second)
	}
	if first.SessionID != "s1" {
		t.Fatalf("SessionID = %q, want s1", first.SessionID)
	}
}

// TestAskerBlocksUntilAnswered pins the no-timeout decision: the loop waits
// as long as the human takes. Hermes fails closed at 300s, which in a night
// run means an agent refused at 3am and nothing to look at in the morning.
func TestAskerBlocksUntilAnswered(t *testing.T) {
	release := make(chan Decision)
	g := NewGate(AskerFunc(func(ctx context.Context, _ Request) (Decision, error) {
		select {
		case d := <-release:
			return d, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}))

	done := make(chan bool)
	go func() {
		ok, _ := g.Check(context.Background(), "s1", bashCall(t, "go build ./..."))
		done <- ok
	}()

	select {
	case <-done:
		t.Fatal("Check returned before the human answered")
	case <-time.After(100 * time.Millisecond):
		// still waiting, which is the point
	}

	release <- DecisionOnce
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("the answered call was refused")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Check did not return after the answer")
	}
}

func TestFormatPromptShowsCommandAndScope(t *testing.T) {
	req := Classify(bashCall(t, "git commit -am 'wip'"))

	prompt := FormatPrompt(req)

	if !strings.Contains(prompt, "git commit -am 'wip'") {
		t.Fatalf("prompt = %q, want the full command", prompt)
	}
	// Showing the signature is what makes session/always an informed choice.
	if !strings.Contains(prompt, "Bash:git commit") {
		t.Fatalf("prompt = %q, want the signature being granted", prompt)
	}
}

func TestWouldAskMatchesWhetherCheckActuallyAsks(t *testing.T) {
	asker := &recordingAsker{decision: DecisionSession}
	g := NewGate(asker)

	// A read-only tool never asks.
	readCall := call(t, "Read", map[string]any{"path": "notes.md"})
	if _, will := g.WouldAsk(readCall); will {
		t.Error("WouldAsk(Read) = true, salt okuma araçları sormaz")
	}

	// A write does, until the signature is granted.
	writeCall := bashCall(t, "go test ./...")
	if _, will := g.WouldAsk(writeCall); !will {
		t.Fatal("WouldAsk(go test) = false, henüz izin verilmedi")
	}
	if allowed, _ := g.Check(context.Background(), "sess-1", writeCall); !allowed {
		t.Fatal("Check reddetti")
	}
	// The session grant just made is exactly what WouldAsk has to see.
	if _, will := g.WouldAsk(bashCall(t, "go test ./internal/...")); will {
		t.Error("WouldAsk = true, oturum izni verilmiş imza için sormamalı")
	}
}

// WouldAsk exists so the caller can persist a pause before Check blocks; it
// must not itself count as an attempt.
func TestWouldAskChangesNothing(t *testing.T) {
	asker := &recordingAsker{decision: DecisionOnce}
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	g := NewGate(asker, WithAudit(audit))

	for i := 0; i < 3; i++ {
		g.WouldAsk(bashCall(t, "rm notes.md"))
	}

	if asker.count() != 0 {
		t.Errorf("WouldAsk asker'a %d kez gitti, hiç gitmemeliydi", asker.count())
	}
	if _, err := os.Stat(audit); !os.IsNotExist(err) {
		t.Error("WouldAsk denetim satırı yazdı")
	}
	if grants := g.SessionGrants(); len(grants) != 0 {
		t.Errorf("WouldAsk izin verdi: %v", grants)
	}
}

// A blocklisted call never reaches a human, so nothing can be waiting on it.
func TestWouldAskIsFalseForBlockedCalls(t *testing.T) {
	g := NewGate(&recordingAsker{decision: DecisionAlways})

	req, will := g.WouldAsk(bashCall(t, "rm -rf /"))
	if will {
		t.Error("kara listedeki çağrı için WouldAsk = true")
	}
	if req.Risk != RiskBlocked {
		t.Errorf("Risk = %q, want blocked", req.Risk)
	}
}

// The asker has to receive the id the caller minted, not one the gate made up:
// the persisted pending file, the event the user sees and the endpoint their
// answer goes to are all keyed by that one value.
func TestCheckWithIDPassesRoutingFieldsToTheAsker(t *testing.T) {
	asker := &recordingAsker{decision: DecisionOnce}
	g := NewGate(asker)

	g.CheckWithID(context.Background(), "sess-42", "ap-verilen", bashCall(t, "go build ./..."))

	asker.mu.Lock()
	defer asker.mu.Unlock()
	if len(asker.asked) != 1 {
		t.Fatalf("asked = %d", len(asker.asked))
	}
	if asker.asked[0].ID != "ap-verilen" {
		t.Errorf("ID = %q, want ap-verilen", asker.asked[0].ID)
	}
	if asker.asked[0].SessionID != "sess-42" {
		t.Errorf("SessionID = %q, want sess-42", asker.asked[0].SessionID)
	}
}

// Check mints its own id, and two calls must not collide - a shared id would
// let one decision answer a different question.
func TestCheckMintsADistinctIDPerAttempt(t *testing.T) {
	asker := &recordingAsker{decision: DecisionOnce}
	g := NewGate(asker)

	g.Check(context.Background(), "sess-1", bashCall(t, "go build ./..."))
	g.Check(context.Background(), "sess-1", bashCall(t, "go build ./..."))

	asker.mu.Lock()
	defer asker.mu.Unlock()
	if len(asker.asked) != 2 {
		t.Fatalf("asked = %d", len(asker.asked))
	}
	if asker.asked[0].ID == "" || asker.asked[1].ID == "" {
		t.Fatal("Check kimlik üretmedi")
	}
	if asker.asked[0].ID == asker.asked[1].ID {
		t.Errorf("iki deneme aynı kimliği aldı: %q", asker.asked[0].ID)
	}
}

func TestNewIDIsUnique(t *testing.T) {
	seen := make(map[string]bool, 1000)
	for i := 0; i < 1000; i++ {
		id := NewID()
		if id == "" {
			t.Fatal("NewID boş döndü")
		}
		if seen[id] {
			t.Fatalf("çakışan kimlik: %q", id)
		}
		seen[id] = true
	}
}

func TestValidDecisionAcceptsOnlyHumanAnswers(t *testing.T) {
	for _, d := range []Decision{DecisionOnce, DecisionSession, DecisionAlways, DecisionDeny} {
		if !ValidDecision(d) {
			t.Errorf("ValidDecision(%q) = false", d)
		}
	}
	for _, d := range []Decision{DecisionAuto, DecisionBlocked, "", "evet", "ONCE"} {
		if ValidDecision(d) {
			t.Errorf("ValidDecision(%q) = true", d)
		}
	}
}

// --- ExternalClassifier wiring (OA-02 design doc 5.3) ---
//
// These tests only exercise the plumbing itself with a trivial fake
// classifier - internal/mcpapproval owns the real, policy-aware
// implementation and its own fixture-based tests.

func TestExternalClassifierIsUsedWhenItRecognizesTheCall(t *testing.T) {
	asker := &recordingAsker{decision: DecisionOnce}
	classifier := ExternalClassifierFunc(func(c tools.Call) (Request, bool) {
		if c.Name != "ext_abc123_ping" {
			return Request{}, false
		}
		return Request{Tool: c.Name, Risk: RiskExternal, Signatures: []string{"mcp_exact:xyz"}, Summary: "penpot.ping"}, true
	})
	g := NewGate(asker, WithExternalClassifier(classifier))

	ok, _ := g.Check(context.Background(), "s1", call(t, "ext_abc123_ping", map[string]any{}))
	if !ok {
		t.Fatal("expected approval")
	}
	if asker.count() != 1 || asker.asked[0].Summary != "penpot.ping" {
		t.Fatalf("asker.asked = %+v, want one request classified by the external classifier", asker.asked)
	}
}

func TestExternalClassifierFallsThroughToNativeForUnrecognizedCalls(t *testing.T) {
	asker := &recordingAsker{decision: DecisionOnce}
	classifier := ExternalClassifierFunc(func(tools.Call) (Request, bool) { return Request{}, false })
	g := NewGate(asker, WithExternalClassifier(classifier))

	ok, _ := g.Check(context.Background(), "s1", call(t, "Read", map[string]any{"path": "x.go"}))
	if !ok {
		t.Fatal("Read was refused; a configured external classifier must not change native classification")
	}
	if asker.count() != 0 {
		t.Fatal("Read reached the asker even though the external classifier declined it")
	}
}

func TestExternalClassifierBlockedRiskNeverAsks(t *testing.T) {
	asker := &recordingAsker{decision: DecisionOnce}
	classifier := ExternalClassifierFunc(func(c tools.Call) (Request, bool) {
		return Request{Tool: c.Name, Risk: RiskBlocked, Reason: "mcp_policy: approval=deny"}, true
	})
	g := NewGate(asker, WithExternalClassifier(classifier))

	ok, res := g.Check(context.Background(), "s1", call(t, "ext_abc123_shell", map[string]any{}))
	if ok || !res.IsError {
		t.Fatalf("Check = (%v, %+v), want a refusal", ok, res)
	}
	if asker.count() != 0 {
		t.Fatal("a policy-denied call reached the asker")
	}
}

func TestWouldAskAndEvaluateAgreeOnExternalClassification(t *testing.T) {
	asker := &recordingAsker{decision: DecisionOnce}
	classifier := ExternalClassifierFunc(func(c tools.Call) (Request, bool) {
		return Request{Tool: c.Name, Risk: RiskExternal, Signatures: []string{"mcp_exact:xyz"}}, true
	})
	g := NewGate(asker, WithExternalClassifier(classifier))
	c := call(t, "ext_abc123_ping", map[string]any{})

	previewReq, willAsk := g.WouldAsk(c)
	if !willAsk {
		t.Fatal("WouldAsk = false, want true (no standing grant yet)")
	}

	out := g.Evaluate(context.Background(), "s1", NewID(), c)
	if out.Request.Risk != previewReq.Risk || len(out.Request.Signatures) != len(previewReq.Signatures) {
		t.Fatalf("WouldAsk classified %+v but Evaluate classified %+v - UI preview and execution disagreed", previewReq, out.Request)
	}
}

func TestChainOfPermittedCommandsRunsWithoutAsking(t *testing.T) {
	asker := &recordingAsker{decision: DecisionSession}
	g := NewGate(asker)
	ctx := context.Background()

	g.Check(ctx, "s1", bashCall(t, "git status"))
	g.Check(ctx, "s1", bashCall(t, "head -20 notes.md"))
	if asker.count() != 2 {
		t.Fatalf("setup: asked %d times, want 2", asker.count())
	}

	if _, will := g.WouldAsk(bashCall(t, "git status | head -5 && git status")); will {
		t.Fatal("a chain whose every command is permitted still asks")
	}
	if ok, _ := g.Check(ctx, "s1", bashCall(t, "git status | head -5")); !ok || asker.count() != 2 {
		t.Fatalf("chain was not waved through (ok=%v asked=%d)", ok, asker.count())
	}
}

func TestChainStillNeedsEveryCommandPermitted(t *testing.T) {
	// A session grant for one command must not carry another one appended to it.
	g := NewGate(&recordingAsker{decision: DecisionSession})
	g.Check(context.Background(), "s1", bashCall(t, "go test ./..."))

	if _, will := g.WouldAsk(bashCall(t, "go test ./... && git commit -m x")); !will {
		t.Fatal("a chain carried an unapproved command on another command's grant")
	}
}

func TestAlwaysOnAChainStoresEachCommandSeparately(t *testing.T) {
	list, err := LoadAllowlist("")
	if err != nil {
		t.Fatal(err)
	}
	asker := &recordingAsker{decision: DecisionAlways}
	// H5.1b (N11): the cd has to land inside the gate's root to be grantable;
	// it was `cd /tmp/x` with no root before.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	g := NewGate(asker, WithAllowlist(list), WithAgentID("reviewer"), WithWorkdir(root))

	g.Check(context.Background(), "s1", bashCall(t, "cd sub && git status | head -20"))

	for _, signature := range []string{"Bash:cd sub", "Bash:git status", "Bash:head"} {
		if !list.Allows("reviewer", signature) {
			t.Fatalf("%s was not stored for reviewer", signature)
		}
	}
	if list.Allows("coder", "Bash:git status") {
		t.Fatal("the grant leaked to another agent")
	}
	if _, will := NewGate(DenyAll, WithAllowlist(list), WithAgentID("reviewer"), WithWorkdir(root)).WouldAsk(bashCall(t, "git status | head -3")); will {
		t.Fatal("a stored chain permission does not cover a different chain of the same commands")
	}
}

func TestM10105CancelledAskerCannotGrantPermission(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gate := NewGate(AskerFunc(func(context.Context, Request) (Decision, error) { cancel(); return DecisionAlways, nil }))
	out := gate.Evaluate(ctx, "s", "card", tools.Call{Name: "Write", Input: json.RawMessage(`{"path":"a","content":"b"}`)})
	if out.Allowed || out.Decision != DecisionDeny {
		t.Fatalf("cancelled gate allowed: %+v", out)
	}
}
