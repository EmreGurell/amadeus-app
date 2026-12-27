package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/callerenv"
)

func TestBashRunsInWorkdir(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "not.txt", "merhaba\n")

	res := run(t, NewBash(w), map[string]any{"command": "cat not.txt"})

	if res.IsError {
		t.Fatalf("bash failed: %s", res.Output)
	}
	if res.Output != "merhaba" {
		t.Fatalf("Output = %q, want %q", res.Output, "merhaba")
	}
}

// TestBashInterleavesStdoutAndStderr: a model debugging a failed build needs
// the two streams in the order they actually happened.
func TestBashInterleavesStdoutAndStderr(t *testing.T) {
	w, _ := newTestWorkdir(t)

	res := run(t, NewBash(w), map[string]any{"command": "echo bir; echo iki >&2; echo uc"})

	if res.IsError {
		t.Fatalf("bash failed: %s", res.Output)
	}
	for _, want := range []string{"bir", "iki", "uc"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("Output = %q, want it to contain %q", res.Output, want)
		}
	}
}

// TestBashNonZeroExitCarriesOutput: `go test` failing is data the model needs,
// not a lost turn. The exit code and everything printed must come back.
func TestBashNonZeroExitCarriesOutput(t *testing.T) {
	w, _ := newTestWorkdir(t)

	res := run(t, NewBash(w), map[string]any{"command": "echo 'FAIL: TestX'; exit 3"})

	if !res.IsError {
		t.Fatal("a non-zero exit should be surfaced as an error Result")
	}
	if !strings.Contains(res.Output, "3") {
		t.Fatalf("Output = %q, want the exit code", res.Output)
	}
	if !strings.Contains(res.Output, "FAIL: TestX") {
		t.Fatalf("Output = %q, want the command's own output kept", res.Output)
	}
}

func TestBashTimeoutKeepsPartialOutput(t *testing.T) {
	w, _ := newTestWorkdir(t)

	res := run(t, NewBash(w), map[string]any{
		"command":    "echo 'ilk satır'; sleep 5",
		"timeout_ms": 1000,
	})

	if !res.IsError || !strings.HasPrefix(res.Output, ClassTimeout+":") {
		t.Fatalf("Output = %q, want %s", res.Output, ClassTimeout)
	}
	// A suite that hung after printing three failures is far more useful with
	// those failures attached.
	if !strings.Contains(res.Output, "ilk satır") {
		t.Fatalf("Output = %q, want the output produced before the kill", res.Output)
	}
}

func TestBashValidatesTimeoutRange(t *testing.T) {
	w, _ := newTestWorkdir(t)
	tool := NewBash(w)

	for _, ms := range []int{500, 900_000} {
		res := run(t, tool, map[string]any{"command": "echo x", "timeout_ms": ms})
		if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
			t.Fatalf("timeout_ms=%d -> %q, want invalid_input", ms, res.Output)
		}
	}
}

func TestBashRejectsEmptyCommand(t *testing.T) {
	w, _ := newTestWorkdir(t)
	tool := NewBash(w)

	for _, cmd := range []string{"", "   "} {
		res := run(t, tool, map[string]any{"command": cmd})
		if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
			t.Fatalf("command=%q -> %q, want invalid_input", cmd, res.Output)
		}
	}
}

func TestBashRejectsUnknownField(t *testing.T) {
	w, _ := newTestWorkdir(t)

	res := run(t, NewBash(w), map[string]any{"command": "echo x", "cwd": "/tmp"})

	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("Output = %q, want invalid_input for an unknown field", res.Output)
	}
}

func TestBashEmptySuccessIsExplicit(t *testing.T) {
	w, _ := newTestWorkdir(t)

	res := run(t, NewBash(w), map[string]any{"command": "true"})

	if res.IsError {
		t.Fatalf("bash failed: %s", res.Output)
	}
	// Returning "" would leave the model guessing whether the tool ran at all.
	if !strings.Contains(res.Output, "çıktı yok") {
		t.Fatalf("Output = %q, want an explicit empty-output message", res.Output)
	}
}

func TestBashHonorsContextCancellation(t *testing.T) {
	w, _ := newTestWorkdir(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	input, _ := json.Marshal(map[string]any{"command": "sleep 5"})
	res := NewBash(w).Execute(ctx, input)

	if !res.IsError || !strings.HasPrefix(res.Output, ClassTimeout+":") {
		t.Fatalf("Output = %q, want %s on a cancelled context", res.Output, ClassTimeout)
	}
}

func TestBashTruncatesHugeOutput(t *testing.T) {
	w, _ := newTestWorkdir(t)

	res := run(t, NewBash(w), map[string]any{
		"command":    "for i in $(seq 1 20000); do echo 'satır satır satır satır'; done",
		"timeout_ms": 60000,
	})

	if res.IsError {
		t.Fatalf("bash failed: %s", res.Output)
	}
	if len(res.Output) > bashMaxChars+200 {
		t.Fatalf("output length = %d, want it capped near %d", len(res.Output), bashMaxChars)
	}
	if !strings.Contains(res.Output, "atlandı") {
		t.Fatalf("Output = %q, want a truncation marker", res.Output)
	}
}

// TestBashWritesLandInWorkdir documents the actual containment story: bash
// starts in the workdir, so a relative write lands inside it. It does NOT
// claim bash cannot leave - `cd` works, and the approval gate plus the
// blocklist are what stand in the way (Amadeus#20, Adım 3).
func TestBashWritesLandInWorkdir(t *testing.T) {
	w, root := newTestWorkdir(t)

	res := run(t, NewBash(w), map[string]any{"command": "echo icerik > yeni.txt"})

	if res.IsError {
		t.Fatalf("bash failed: %s", res.Output)
	}
	got, err := os.ReadFile(filepath.Join(root, "yeni.txt"))
	if err != nil {
		t.Fatalf("file not written into the workdir: %v", err)
	}
	if strings.TrimSpace(string(got)) != "icerik" {
		t.Fatalf("content = %q", got)
	}
}

func TestBashTimeoutKillsChildrenAndReturnsPromptly(t *testing.T) {
	w, _ := newTestWorkdir(t)

	start := time.Now()
	// The shell is killed at the timeout, but the sleeping children hold the
	// output pipe open: before the process-group kill this blocked until they
	// exited (a 60 s limit turned into a 730 s hang).
	res := run(t, NewBash(w), map[string]any{
		"command":    "sleep 30 & sleep 30",
		"timeout_ms": 1000,
	})
	elapsed := time.Since(start)

	if !res.IsError || !strings.HasPrefix(res.Output, ClassTimeout+":") {
		t.Fatalf("Output = %q, want %s", res.Output, ClassTimeout)
	}
	if elapsed > 8*time.Second {
		t.Fatalf("Execute took %s, want it to return shortly after the 1s timeout", elapsed)
	}
}

func TestBashReturnsWhenBackgroundChildKeepsPipeOpen(t *testing.T) {
	w, _ := newTestWorkdir(t)

	start := time.Now()
	// The foreground work finishes at once; the background sleep inherited the
	// pipe and must not hold the call open.
	res := run(t, NewBash(w), map[string]any{
		"command":    "(sleep 30) & echo bitti",
		"timeout_ms": 60000,
	})
	elapsed := time.Since(start)

	if res.IsError || !strings.Contains(res.Output, "bitti") {
		t.Fatalf("Output = %q (error=%v), want success containing bitti", res.Output, res.IsError)
	}
	if elapsed > 8*time.Second {
		t.Fatalf("Execute took %s, want it to return a few seconds after the foreground finished", elapsed)
	}
}

// A command the session runs knows whose it is, and never inherits another
// session's id from the gateway's own environment.
func TestBashTellsTheCommandWhichSessionItBelongsTo(t *testing.T) {
	t.Setenv("AMADEUS_SESSION_ID", "inherited-from-the-gateway")
	w, _ := newTestWorkdir(t)
	input, err := json.Marshal(map[string]any{"command": `printf '%s' "${AMADEUS_SESSION_ID-unset}"`})
	if err != nil {
		t.Fatal(err)
	}
	with := NewBash(w).Execute(callerenv.WithSession(context.Background(), "sess-42"), input)
	if with.IsError || with.Output != "sess-42" {
		t.Fatalf("with a session: %+v", with)
	}
	without := NewBash(w).Execute(context.Background(), input)
	if without.IsError || without.Output != "unset" {
		t.Fatalf("without a session: %+v", without)
	}
}
