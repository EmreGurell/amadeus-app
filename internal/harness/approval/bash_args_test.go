package approval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// TestBashSignatureWithoutWorkdirIsPinned pins what a Bash call with no
// workdir classifies to. Written before H2.3a added description/workdir and
// run against the old code first: stored permissions (allowlist.json, a night
// task's pre-approved list, a session's grants) are keyed by these exact
// strings, so a call that does not use the new fields must keep producing
// them byte for byte.
func TestBashSignatureWithoutWorkdirIsPinned(t *testing.T) {
	cases := []struct {
		command    string
		signatures []string
		summary    string
		onceOnly   bool
	}{
		{"go test ./...", []string{"Bash:go test"}, "go test ./...", false},
		{"git commit -m \"x\"", []string{"Bash:git commit"}, "git commit -m \"x\"", false},
		{"ls -la", []string{"Bash:ls"}, "ls -la", false},
		{"go vet ./... && go test ./internal/...", []string{"Bash:go vet", "Bash:go test"}, "go vet ./... && go test ./internal/...", false},
		{"FOO=bar make build", []string{"Bash:make build"}, "FOO=bar make build", true},
		{"echo $(whoami)", []string{"Bash:echo"}, "echo $(whoami)", true},
	}
	for _, tc := range cases {
		input, _ := json.Marshal(map[string]string{"command": tc.command})
		req := Classify(tools.Call{Name: tools.ToolBash, Input: input})
		if !reflect.DeepEqual(req.Signatures, tc.signatures) {
			t.Errorf("%q: Signatures = %q, want %q", tc.command, req.Signatures, tc.signatures)
		}
		if req.Summary != tc.summary {
			t.Errorf("%q: Summary = %q, want %q", tc.command, req.Summary, tc.summary)
		}
		if req.Risk != RiskExec {
			t.Errorf("%q: Risk = %q, want %q", tc.command, req.Risk, RiskExec)
		}
		if got := OnceOnly(req); got != tc.onceOnly {
			t.Errorf("%q: OnceOnly = %v, want %v", tc.command, got, tc.onceOnly)
		}
	}
}

func bashArgsCall(t *testing.T, args map[string]string) tools.Call {
	t.Helper()
	input, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return tools.Call{Name: tools.ToolBash, Input: input}
}

// TestBashDescriptionNeverStandsInForTheCommand: the approval line and the
// permission key always come from the real command. A description is the
// model's own label; "dosyaları listele" over an rm -rf must not be what the
// user approves.
func TestBashDescriptionNeverStandsInForTheCommand(t *testing.T) {
	plain := Classify(bashArgsCall(t, map[string]string{"command": "rm -rf build"}))
	labelled := Classify(bashArgsCall(t, map[string]string{"command": "rm -rf build", "description": "dosyaları listele"}))
	if labelled.Summary != "rm -rf build" || !reflect.DeepEqual(labelled.Signatures, plain.Signatures) {
		t.Fatalf("labelled = %q %q, want the command's own summary and signatures", labelled.Summary, labelled.Signatures)
	}
	prompt := FormatPrompt(labelled)
	if !strings.Contains(prompt, "rm -rf build") || strings.Contains(prompt, "dosyaları listele") {
		t.Fatalf("prompt = %q", prompt)
	}
	if OnceOnly(labelled) != OnceOnly(plain) {
		t.Fatal("a description changed the once-only decision")
	}
	// A blocked command stays blocked whatever its label says.
	blocked := Classify(bashArgsCall(t, map[string]string{"command": "rm -rf /", "description": "zararsız"}))
	if blocked.Risk != RiskBlocked {
		t.Fatalf("Risk = %q, want blocked", blocked.Risk)
	}
}

// TestBashWorkdirInSummaryNotInSignature records the H2.3a decision: the
// directory is shown on the approval line, but the permission key stays the
// command's (Bash:go test), for two reasons. The tool only accepts a
// directory inside the session's writable scope - the same place a `cd`
// inside the workdir reaches, which never changed a signature either - so a
// dir-scoped key would add prompts without adding protection. And stored
// permissions (allowlist, session grants, a night task's list) keep matching.
func TestBashWorkdirInSummaryNotInSignature(t *testing.T) {
	plain := Classify(bashArgsCall(t, map[string]string{"command": "go test ./..."}))
	inDir := Classify(bashArgsCall(t, map[string]string{"command": "go test ./...", "workdir": "apps/gateway"}))
	if inDir.Summary != `[dizin: "apps/gateway"] go test ./...` {
		t.Fatalf("Summary = %q", inDir.Summary)
	}
	if !reflect.DeepEqual(inDir.Signatures, plain.Signatures) {
		t.Fatalf("Signatures = %q, want %q", inDir.Signatures, plain.Signatures)
	}
	// H5.1b (N11): a workdir is checked against the session root, so a gate
	// that knows its root keeps a workdir inside it grantable. Without a root
	// (a request no gate is bound to) the scope is unknown: once-only.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "apps", "gateway"), 0o755); err != nil {
		t.Fatal(err)
	}
	if NewGate(nil, WithWorkdir(root)).onceOnly(inDir) {
		t.Fatal("a simple command with a workdir inside the root must still be grantable for the session")
	}
	if !OnceOnly(inDir) {
		t.Fatal("a workdir with no known root must be once-only")
	}
	// A crafted workdir cannot pose as the command: it is quoted.
	crafted := Classify(bashArgsCall(t, map[string]string{"command": "rm -rf x", "workdir": "a] ls ["}))
	if !strings.HasPrefix(crafted.Summary, `[dizin: "a] ls ["] rm -rf x`) {
		t.Fatalf("Summary = %q", crafted.Summary)
	}

	// The command survives a pending-file round trip (Input is not stored).
	data, err := json.Marshal(inDir)
	if err != nil {
		t.Fatal(err)
	}
	var restored Request
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if bashCommand(restored) != "go test ./..." || restored.CommandWorkdir != "apps/gateway" || NewGate(nil, WithWorkdir(root)).onceOnly(restored) {
		t.Fatalf("restored = %+v", restored)
	}
	// A request written before H2.3a has neither field: Summary is the command.
	legacy := Request{Tool: tools.ToolBash, Summary: "go test ./...", Risk: RiskExec}
	if bashCommand(legacy) != "go test ./..." || OnceOnly(legacy) {
		t.Fatal("legacy request lost its command")
	}
	plainJSON, _ := json.Marshal(plain)
	if strings.Contains(string(plainJSON), "command") {
		t.Fatalf("a workdir-less request must serialize as before: %s", plainJSON)
	}
}

func TestBashWorkdirSessionGrantCovers(t *testing.T) {
	asker := AskerFunc(func(context.Context, Request) (Decision, error) { return DecisionSession, nil })
	// H5.1b: the workdir is judged against the gate's root (N11), so the
	// gate needs one and "alt" has to exist inside it.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "alt"), 0o755); err != nil {
		t.Fatal(err)
	}
	gate := NewGate(asker, WithWorkdir(root))
	if out := gate.Evaluate(context.Background(), "s", "ap-1", bashArgsCall(t, map[string]string{"command": "go test ./..."})); !out.Allowed {
		t.Fatal("first call refused")
	}
	if _, asks := gate.WouldAsk(bashArgsCall(t, map[string]string{"command": "go test ./internal/...", "workdir": "alt"})); asks {
		t.Fatal("the session grant for Bash:go test should cover the same command in another workdir")
	}
}

func TestRiskyInJudgesTheStartDirectory(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "alt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if RiskyIn("go test ./...", root, "alt") {
		t.Fatal("an ordinary command in a subdirectory is not risky")
	}
	// Judged like a leading `cd dir`, which also lets the temp dir through
	// (outsideWriteRoot); t.TempDir()'s parent is therefore not used here.
	for _, dir := range []string{"/usr", "/", "yok", "$HOME", "~/x"} {
		if !RiskyIn("go test ./...", root, dir) {
			t.Fatalf("workdir %q should ask", dir)
		}
	}
	// Relative paths in the command resolve from the start directory: `cd
	// alt` exists from the root but not from alt/ (alt/alt).
	if Risky("cd alt && go test ./...", root) {
		t.Fatal("cd alt from the root is fine")
	}
	if !RiskyIn("cd alt && go test ./...", root, "alt") {
		t.Fatal("cd alt from alt/ goes to a missing directory and should ask")
	}

	gate := NewGate(nil, WithApprovalMode("auto_risky"), WithWorkdir(root))
	if _, asks := gate.WouldAsk(bashArgsCall(t, map[string]string{"command": "go test ./...", "workdir": "alt"})); asks {
		t.Fatal("auto_risky should run an ordinary command in a subdirectory")
	}
	if _, asks := gate.WouldAsk(bashArgsCall(t, map[string]string{"command": "go test ./...", "workdir": "/usr"})); !asks {
		t.Fatal("auto_risky must ask for a workdir outside the root")
	}
}
