package taskrunner

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/cliexec"
	"amadeus/internal/harness/engine"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// These tests run the real server-task chain end to end: a fake CLI that is
// a real subprocess, cliexec's real Executor, a real Router with real
// receipts, the real engine resolution, and the real Runner against the
// in-package fake backend (runner_test.go). Stubbing the Router out would
// have hidden both defects this file covers - each of them lives exactly in
// the seam between two of those pieces.

// fakeCLI writes an executable shell script and returns its path. The script
// stands in for claude/codex: it ignores the brand-real argv cliexec builds
// and just produces the stdout/stderr/exit code the test needs.
func fakeCLI(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-cli.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatalf("fake CLI yazılamadı: %v", err)
	}
	return path
}

type gatewayFixture struct {
	executor    *GatewayExecutor
	receiptsDir string
}

func newGatewayFixture(t *testing.T, script, workDir string) gatewayFixture {
	t.Helper()
	configDir := t.TempDir()

	accountsPath := filepath.Join(configDir, "accounts.yaml")
	accountsYAML := "accounts:\n" +
		"  - id: claude-1\n    brand: claude\n    command: " + script + "\n    active: true\n"
	if err := os.WriteFile(accountsPath, []byte(accountsYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	pool, err := accounts.Load(accountsPath)
	if err != nil {
		t.Fatalf("accounts.Load: %v", err)
	}

	agentsPath := filepath.Join(configDir, "agents.yaml")
	agentsYAML := "agents:\n  - id: hera\n    name: Hera\n    brand: claude\n"
	if err := os.WriteFile(agentsPath, []byte(agentsYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	agentTable, err := agents.Load(agentsPath)
	if err != nil {
		t.Fatalf("agents.Load: %v", err)
	}

	receiptsDir := t.TempDir()
	rt := router.New(pool, cliexec.New(configDir), receipt.NewWriter(receiptsDir), router.WithAgents(agentTable))
	return gatewayFixture{
		executor: &GatewayExecutor{
			Router:  rt,
			Engine:  &engine.Deps{Accounts: pool, Agents: agentTable},
			WorkDir: workDir,
		},
		receiptsDir: receiptsDir,
	}
}

// runOneTask drives the fixture through the real Runner and returns the row
// the fake backend ended up with.
func runOneTask(t *testing.T, fixture gatewayFixture, wantStatus string) fakeTask {
	t.Helper()
	backend := newFakeBackend(t, Task{ID: 1, Prompt: "işi yap", RequestedAgentID: "hera", SessionID: "s1", Mode: "single"})
	runner := newTestRunner(t, backend, fixture.executor, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	done := runAsync(runner, ctx)
	backend.waitStatus(t, 1, wantStatus)
	cancel()
	waitDone(t, done)
	return backend.snapshot(1)
}

func receiptResults(t *testing.T, dir string) []receipt.Receipt {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []receipt.Receipt
	for _, entry := range entries {
		file, err := os.Open(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			var rec receipt.Receipt
			if err := json.Unmarshal(scanner.Bytes(), &rec); err != nil {
				t.Fatalf("makbuz satırı: %v", err)
			}
			out = append(out, rec)
		}
		file.Close()
	}
	return out
}

// QA-2. Before this, Route returned (Response, nil) for a non-zero exit, the
// executor ignored ExitCode, and the runner reported the task done - a CLI
// that had lost its login produced a "finished" task (and fired the queue's
// success rules) with the CLI's error text as its answer.
func TestServerTaskFailsWhenCLIExitsNonZero(t *testing.T) {
	script := fakeCLI(t, `echo "yarım cevap"
echo 'login failed: api_key="alpha beta gamma"' >&2
exit 1`)
	fixture := newGatewayFixture(t, script, t.TempDir())

	task := runOneTask(t, fixture, "error")

	if task.status != "error" {
		t.Fatalf("görev durumu = %q, istenen error", task.status)
	}
	// The stdout a failed CLI produced is kept, so the failed row still shows
	// what the agent said - it just isn't a success any more.
	if !strings.Contains(task.output, "yarım cevap") {
		t.Fatalf("başarısız görevin çıktısı kaybedildi: %q", task.output)
	}
	if task.accountID != "claude-1" {
		t.Fatalf("hesap = %q", task.accountID)
	}
	for _, want := range []string{"exit code 1", "login failed", "claude-1"} {
		if !strings.Contains(task.errorMessage, want) {
			t.Fatalf("hata mesajında %q yok: %q", want, task.errorMessage)
		}
	}
	// The diagnostic travels through the router's masking (stderrdiag.go),
	// never as raw stderr.
	for _, leak := range []string{"alpha beta gamma", "alpha"} {
		if strings.Contains(task.errorMessage, leak) {
			t.Fatalf("hata mesajı sırrı sızdırdı (%q): %q", leak, task.errorMessage)
		}
	}
	if !strings.Contains(task.errorMessage, "[gizlendi]") {
		t.Fatalf("maskeleme işareti yok: %q", task.errorMessage)
	}

	receipts := receiptResults(t, fixture.receiptsDir)
	if len(receipts) != 1 {
		t.Fatalf("makbuz sayısı = %d", len(receipts))
	}
	// Receipt and task status now agree: both say this run failed.
	if receipts[0].Result != receipt.ResultError || receipts[0].ExitCode != 1 {
		t.Fatalf("makbuz = %+v", receipts[0])
	}
	if strings.Contains(receipts[0].ErrorMessage, "alpha beta gamma") {
		t.Fatalf("makbuz sırrı sızdırdı: %q", receipts[0].ErrorMessage)
	}
}

func TestServerTaskSucceedsWhenCLIExitsZero(t *testing.T) {
	fixture := newGatewayFixture(t, fakeCLI(t, `echo "tamamlandı"`), t.TempDir())

	task := runOneTask(t, fixture, "done")

	if task.status != "done" || !strings.Contains(task.output, "tamamlandı") {
		t.Fatalf("başarılı görev = %+v", task)
	}
	receipts := receiptResults(t, fixture.receiptsDir)
	if len(receipts) != 1 || receipts[0].Result != receipt.ResultSuccess {
		t.Fatalf("makbuz = %+v", receipts)
	}
}

func TestGatewayExecutorRoutesPersonaFreeModelTarget(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "argv.txt")
	workDir := t.TempDir()
	fixture := newGatewayFixture(t, fakeCLI(t, "printf '%s\\n' \"$@\" > "+argsFile+"\necho model-ok"), workDir)
	result, err := fixture.executor.Execute(context.Background(), Task{
		ID: 7, Prompt: "run", SessionID: "flat-model", TargetBrand: "claude",
		Model: "claude-opus-4-1-20250805", RequestedAccountID: "claude-1", Effort: "high", Fast: true,
	}, ApprovalHooks{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if strings.TrimSpace(result.Output) != "model-ok" || result.AccountID != "claude-1" {
		t.Fatalf("result = %+v", result)
	}
	argv, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--model", "claude-opus-4-1-20250805", "--effort", "high", "--settings", `{"fastMode":true}`}
	got := strings.Split(strings.TrimSpace(string(argv)), "\n")
	for i := 0; i+len(want) <= len(got); i++ {
		if reflect.DeepEqual(got[i:i+len(want)], want) {
			return
		}
	}
	t.Fatalf("CLI args = %q, missing %v", got, want)
}

func TestGatewayExecutorRejectsModelOptionsOnNativePath(t *testing.T) {
	executor := &GatewayExecutor{}
	_, err := executor.executeNative(context.Background(), Task{Model: "claude-opus-4-1"}, engine.Request{}, ApprovalHooks{})
	if err == nil || !strings.Contains(err.Error(), "native harness düz model") {
		t.Fatalf("native model target error = %v", err)
	}
}

// QA-6. GatewayExecutor.WorkDir reached the native engine but never the
// Router request, so the CLI subprocess inherited the gateway's own cwd -
// the directory holding accounts, harness state and receipts. A coding agent
// writing files there is the failure this test exists to prevent.
func TestServerTaskCLIRunsInConfiguredWorkDir(t *testing.T) {
	gatewayHome := t.TempDir()
	t.Chdir(gatewayHome)

	workDir := t.TempDir()
	fixture := newGatewayFixture(t, fakeCLI(t, `pwd -P`), workDir)

	task := runOneTask(t, fixture, "done")

	wantDir, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		t.Fatal(err)
	}
	gotDir := strings.TrimSpace(task.output)
	if gotDir != wantDir {
		t.Fatalf("CLI çalışma dizini = %q, istenen %q", gotDir, wantDir)
	}
	if resolvedHome, err := filepath.EvalSymlinks(gatewayHome); err == nil && gotDir == resolvedHome {
		t.Fatalf("CLI gateway'in kendi dizininde çalıştı: %q", gotDir)
	}
}

// An unusable root fails the task loudly instead of silently falling back to
// the gateway's cwd - the same directory QA-6 is about.
func TestGatewayExecutorRefusesUnusableWorkDir(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "dosya")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, workDir := range map[string]string{
		"boş":         "",
		"yok":         filepath.Join(t.TempDir(), "olmayan"),
		"dizin değil": notADir,
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newGatewayFixture(t, fakeCLI(t, `echo hi`), workDir)
			_, err := fixture.executor.Execute(context.Background(),
				Task{ID: 1, RequestedAgentID: "hera", SessionID: "s1"}, ApprovalHooks{})
			if err == nil || !strings.Contains(err.Error(), "çalışma kökü") {
				t.Fatalf("hata = %v", err)
			}
		})
	}
}
