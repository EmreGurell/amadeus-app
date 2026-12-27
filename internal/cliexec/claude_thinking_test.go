package cliexec

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// These fakes mirror the CLI: --version skips option validation, whereas
// stream-json validates flags. Probe stdin must be closed and contain no prompt.
func writeThinkingCLI(t *testing.T, probe string, rejectFlag bool) (command, probes, args string) {
	t.Helper()
	dir := t.TempDir()
	command = filepath.Join(dir, "claude-fixture")
	probes = filepath.Join(dir, "probes")
	args = filepath.Join(dir, "args")
	reject := ""
	if rejectFlag {
		reject = `for arg do
  if [ "$arg" = '--thinking-display' ]; then
    printf '%s\n' 'error: unknown option --thinking-display' >&2
    exit 1
  fi
done
`
	}
	body := fmt.Sprintf(`#!/bin/sh
for arg do
  if [ "$arg" = '--version' ]; then
    printf 'probe\n' >> %s
    exit 0
  fi
done
if [ "$#" -eq 12 ] && [ "$1" = '-p' ] && [ "$2" = '--input-format' ] && [ "$3" = stream-json ] && [ "$4" = '--output-format' ] && [ "$5" = stream-json ] && [ "$6" = '--verbose' ] && [ "$7" = '--setting-sources' ] && [ "$8" = '' ] && [ "$9" = '--tools' ] && [ "${10}" = '' ] && [ "${11}" = '--thinking-display' ] && [ "${12}" = summarized ]; then
  printf 'probe\n' >> %s
  printf '%%s\n' "$@" > %s
  input=$(cat; printf x)
  if [ "$input" != x ]; then
    printf 'unexpected prompt\n' > %s
    exit 92
  fi
  %s
fi
%sprintf '%%s\n' "$@" > %s
printf '%%s\n' '{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ok"}]}}' '{"type":"result","result":"ok","is_error":false}'
`, shellQuote(probes), shellQuote(probes), shellQuote(probes+".args"), shellQuote(args), probe, reject, shellQuote(args))
	if err := os.WriteFile(command, []byte(body), 0700); err != nil {
		t.Fatal("write fixture CLI")
	}
	return command, probes, args
}

func thinkingTestContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func readThinkingProbeCount(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal("read probe count")
	}
	return strings.Count(string(data), "probe\n")
}

func TestClaudeThinkingDisplayStreamCommands(t *testing.T) {
	for _, support := range []bool{true, false} {
		for _, attachment := range []bool{false, true} {
			for _, resume := range []string{"", "fixture-session"} {
				name := fmt.Sprintf("supported=%t/attachments=%t/resume=%t", support, attachment, resume != "")
				t.Run(name, func(t *testing.T) {
					probe := "exit 0"
					if !support {
						probe = "printf 'error: unknown option --thinking-display\\n' >&2; exit 1"
					}
					command, probes, argsFile := writeThinkingCLI(t, probe, !support)
					e := New(t.TempDir())
					ctx := thinkingTestContext(t)
					account := streamAccount("claude", command)
					extra := []string{"--model", "fixture-model"}
					if attachment {
						cmd, _, cleanup, err := e.buildClaudeAttachmentCommand(ctx, account, extra, "", resume, nil)
						if err != nil {
							t.Fatal("build attachment command failed")
						}
						defer func() { _ = cleanup() }()
						if cmd.Run() != nil {
							t.Fatal("attachment command failed")
						}
					} else {
						onEvent, _ := collectStreamEvents()
						result, err := e.RunStream(ctx, account, "hello", extra, "", resume, nil, onEvent)
						if err != nil || result.ExitCode != 0 || result.Stdout != "ok" {
							t.Fatal("stream command failed")
						}
					}
					data, err := os.ReadFile(argsFile)
					if err != nil {
						t.Fatal("read stream arguments")
					}
					args := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
					count := 0
					for i, arg := range args {
						if arg == "--thinking-display" {
							count++
							if i+1 == len(args) || args[i+1] != "summarized" {
								t.Fatal("thinking display must be summarized")
							}
						}
					}
					if (count == 1) != support || count > 1 {
						t.Fatalf("thinking display flags = %d, supported = %t", count, support)
					}
					if !strings.Contains(string(data), "--model\nfixture-model\n") || (resume != "" && !strings.Contains(string(data), "--resume\n"+resume+"\n")) {
						t.Fatal("existing model/resume arguments lost")
					}
					if got := readThinkingProbeCount(t, probes); got != 1 {
						t.Fatalf("probe count = %d, want 1", got)
					}
				})
			}
		}
	}
}

func TestClaudeThinkingDisplayDetectionCache(t *testing.T) {
	for _, support := range []bool{true, false} {
		t.Run(fmt.Sprint(support), func(t *testing.T) {
			probe := "exit 0"
			if !support {
				probe = "printf 'unknown option --thinking-display\\n' >&2; exit 1"
			}
			command, probes, _ := writeThinkingCLI(t, probe, !support)
			ctx := thinkingTestContext(t)
			const callers = 12
			var wg sync.WaitGroup
			for i := 0; i < callers; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					e := New(t.TempDir())
					cmd, _, cleanup, err := e.buildClaudeAttachmentCommand(ctx, streamAccount("claude", command), nil, "", "", nil)
					if err != nil {
						t.Error("build command failed")
						return
					}
					defer func() { _ = cleanup() }()
					if strings.Contains(strings.Join(cmd.Args, " "), "--thinking-display summarized") != support {
						t.Error("cached capability incorrect")
					}
				}()
			}
			wg.Wait()
			if got := readThinkingProbeCount(t, probes); got != 1 {
				t.Fatalf("concurrent probe count = %d, want 1", got)
			}
			// Normal turns and attachment builders share the same binary cache.
			onEvent, _ := collectStreamEvents()
			if _, err := New(t.TempDir()).RunStream(ctx, streamAccount("claude", command), "hello", nil, "", "", nil, onEvent); err != nil {
				t.Fatal("normal stream failed")
			}
			if got := readThinkingProbeCount(t, probes); got != 1 {
				t.Fatalf("shared probe count = %d, want 1", got)
			}
			claudeThinkingCapabilities.Lock()
			retryAfter := claudeThinkingCapabilities.byPath[command].retryAfter
			claudeThinkingCapabilities.Unlock()
			if !retryAfter.IsZero() {
				t.Fatal("definitive capability result must remain cached until binary changes")
			}
		})
	}
}

func thinkingCommandHasFlag(t *testing.T, ctx context.Context, command string) bool {
	t.Helper()
	cmd, _, cleanup, err := New(t.TempDir()).buildClaudeAttachmentCommand(ctx, streamAccount("claude", command), nil, "", "", nil)
	if err != nil {
		t.Fatal("build fixture command failed")
	}
	defer func() { _ = cleanup() }()
	return strings.Contains(strings.Join(cmd.Args, " "), "--thinking-display summarized")
}

func TestClaudeThinkingDisplayCacheUsesBinaryPathAndMtime(t *testing.T) {
	ctx := thinkingTestContext(t)
	command, probes, _ := writeThinkingCLI(t, "exit 0", false)
	if !thinkingCommandHasFlag(t, ctx, command) {
		t.Fatal("supported binary missing thinking display")
	}
	// A PATH name and an absolute path resolving to the same binary share a probe.
	t.Setenv("PATH", filepath.Dir(command)+string(os.PathListSeparator)+os.Getenv("PATH"))
	if !thinkingCommandHasFlag(t, ctx, filepath.Base(command)) || readThinkingProbeCount(t, probes) != 1 {
		t.Fatal("resolved binary path did not share cache")
	}
	other, otherProbes, _ := writeThinkingCLI(t, "printf 'unknown option --thinking-display\\n' >&2; exit 1", true)
	if thinkingCommandHasFlag(t, ctx, other) || readThinkingProbeCount(t, otherProbes) != 1 {
		t.Fatal("different binary reused another path's capability")
	}
	oldInfo, err := os.Stat(command)
	if err != nil {
		t.Fatal("stat fixture")
	}
	// A pure mtime change must trigger another probe even with the same size.
	updated := oldInfo.ModTime().Add(2 * time.Second)
	if os.Chtimes(command, updated, updated) != nil {
		t.Fatal("update fixture mtime")
	}
	if !thinkingCommandHasFlag(t, ctx, command) || readThinkingProbeCount(t, probes) != 2 {
		t.Fatal("mtime-only change did not invalidate capability cache")
	}
	// Replace this binary in place, leaving the command path unchanged.
	data, err := os.ReadFile(other)
	if err != nil || os.WriteFile(command, data, 0700) != nil {
		t.Fatal("replace fixture")
	}
	updated = updated.Add(2 * time.Second)
	if os.Chtimes(command, updated, updated) != nil {
		t.Fatal("update replacement mtime")
	}
	if thinkingCommandHasFlag(t, ctx, command) || readThinkingProbeCount(t, otherProbes) != 2 {
		t.Fatal("binary update did not invalidate capability cache")
	}
}

func TestClaudeThinkingDisplayProbeFailuresOmitFlag(t *testing.T) {
	for _, tc := range []struct {
		name  string
		probe string
	}{
		{"nonzero", "exit 42"},
		{"unknown-option-with-zero-exit", "printf 'error: unknown option --thinking-display\\n' >&2; exit 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command, _, _ := writeThinkingCLI(t, tc.probe, false)
			ctx := thinkingTestContext(t)
			started := time.Now()
			if thinkingCommandHasFlag(t, ctx, command) {
				t.Fatal("probe failure must omit hidden flag")
			}
			if time.Since(started) > 12*time.Second {
				t.Fatal("capability probe exceeded bounded timeout")
			}
			// A failed probe must not prevent the actual turn from succeeding.
			onEvent, _ := collectStreamEvents()
			result, err := New(t.TempDir()).RunStream(ctx, streamAccount("claude", command), "hello", nil, "", "", nil, onEvent)
			if err != nil || result.ExitCode != 0 || result.Stdout != "ok" {
				t.Fatal("probe failure broke a turn")
			}
		})
	}
	t.Run("missing-binary", func(t *testing.T) {
		if thinkingCommandHasFlag(t, thinkingTestContext(t), filepath.Join(t.TempDir(), "missing")) {
			t.Fatal("missing binary advertised hidden flag")
		}
	})
}

func TestClaudeThinkingDisplayProbeHonorsCancellation(t *testing.T) {
	command, _, _ := writeThinkingCLI(t, "exec sleep 20", false)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	if thinkingCommandHasFlag(t, ctx, command) || time.Since(started) > time.Second {
		t.Fatal("canceled probe did not return promptly without flag")
	}
}

func TestClaudeThinkingDisplayProbeUsesEmptyStreamInput(t *testing.T) {
	command, probes, argsFile := writeThinkingCLI(t, "exit 0", false)
	if !thinkingCommandHasFlag(t, thinkingTestContext(t), command) {
		t.Fatal("valid empty stream probe did not enable flag")
	}
	if got := readThinkingProbeCount(t, probes); got != 1 {
		t.Fatalf("empty stream probe count = %d, want 1", got)
	}
	if _, err := os.Stat(probes + ".args"); err != nil {
		t.Fatal("probe never entered empty stream-json mode")
	}
	// Only an actual turn or a prompt violation writes this file.
	if _, err := os.Stat(argsFile); !os.IsNotExist(err) {
		t.Fatal("probe did not use the exact stream arguments with empty stdin")
	}
}

func TestClaudeThinkingFixtureVersionIgnoresUnknownOptions(t *testing.T) {
	command, _, _ := writeThinkingCLI(t, "exit 0", true)
	cmd := exec.CommandContext(thinkingTestContext(t), command, "--totally-fake-flag", "x", "--version")
	if cmd.Run() != nil {
		t.Fatal("fixture version must skip option validation")
	}
	cmd = exec.CommandContext(thinkingTestContext(t), command, "-p", "--input-format", "stream-json", "--thinking-display", "summarized")
	if cmd.Run() == nil {
		t.Fatal("fixture stream mode must reject unsupported thinking flag")
	}
}

func TestClaudeThinkingDisplayTransientFailuresRetry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure string
	}{
		{"nonzero", "exit 42"},
		{"timeout", "exec sleep 20"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := `if [ ! -f "$0.recovered" ]; then ` + tc.failure + `; fi; exit 0`
			command, probes, _ := writeThinkingCLI(t, probe, false)
			ctx := thinkingTestContext(t)
			started := time.Now()
			if thinkingCommandHasFlag(t, ctx, command) {
				t.Fatal("transient probe failure must omit flag")
			}
			if elapsed := time.Since(started); tc.name == "timeout" && (elapsed < 9*time.Second || elapsed > 12*time.Second) {
				t.Fatal("probe timeout must be approximately ten seconds")
			}
			if os.WriteFile(command+".recovered", nil, 0600) != nil {
				t.Fatal("recover fixture")
			}
			if thinkingCommandHasFlag(t, ctx, command) || readThinkingProbeCount(t, probes) != 1 {
				t.Fatal("transient failure was not cached until retry time")
			}
			claudeThinkingCapabilities.Lock()
			cached := claudeThinkingCapabilities.byPath[command]
			retryAfter := cached.retryAfter
			// Advance only this completed cache entry instead of sleeping ten minutes.
			cached.retryAfter = time.Now().Add(-time.Second)
			claudeThinkingCapabilities.Unlock()
			if delay := retryAfter.Sub(started); delay < 10*time.Minute || delay > 11*time.Minute {
				t.Fatal("transient failure must be retried after ten minutes")
			}
			var wg sync.WaitGroup
			for i := 0; i < 12; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if !thinkingCommandHasFlag(t, ctx, command) {
						t.Error("recovered binary was not detected after retry time")
					}
				}()
			}
			wg.Wait()
			if readThinkingProbeCount(t, probes) != 2 {
				t.Fatal("expired transient cache must share a single retry")
			}
		})
	}
}

func TestClaudeThinkingDisplayProbeDoesNotInheritCredentials(t *testing.T) {
	for _, name := range []string{"AMADEUS_GATEWAY_TOKEN", "ANTHROPIC_API_KEY", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(name, "fixture-secret")
	}
	command, _, _ := writeThinkingCLI(t, `if [ -n "$AMADEUS_GATEWAY_TOKEN$ANTHROPIC_API_KEY$CLAUDE_CONFIG_DIR" ]; then exit 93; fi; exit 0`, false)
	if !thinkingCommandHasFlag(t, thinkingTestContext(t), command) {
		t.Fatal("probe inherited account configuration or credentials")
	}
}

func TestClaudeThinkingDisplayCanceledProbeRetriesNextTurn(t *testing.T) {
	command, probes, _ := writeThinkingCLI(t, `if [ ! -f "$0.recovered" ]; then exec sleep 20; fi; exit 0`, false)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan bool, 1)
	go func() { done <- claudeThinkingDisplaySupported(ctx, command) }()
	// Cancel only after the fixture starts, so both attempts are observable.
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for readThinkingProbeCount(t, probes) == 0 {
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("probe did not start before cancellation deadline")
		}
	}
	cancel()
	select {
	case supported := <-done:
		if supported {
			t.Fatal("canceled detection must omit flag")
		}
	case <-time.After(time.Second):
		t.Fatal("canceled probe did not stop")
	}
	if os.WriteFile(command+".recovered", nil, 0600) != nil {
		t.Fatal("recover canceled fixture")
	}
	if !thinkingCommandHasFlag(t, thinkingTestContext(t), command) || readThinkingProbeCount(t, probes) != 2 {
		t.Fatal("canceled turn must not cache a transient failure for the next turn")
	}
}
