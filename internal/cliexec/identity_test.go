package cliexec

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
)

func TestPrepareIdentityNoIdentityIsNoop(t *testing.T) {
	for _, brand := range []string{"claude", "codex", "ollama", "future-brand"} {
		idArgs, promptPrefix, workDir, cleanup, err := prepareIdentity(brand, "", "/some/workdir")
		if err != nil {
			t.Fatalf("brand %s: unexpected error: %v", brand, err)
		}
		if idArgs != nil || promptPrefix != "" || workDir != "/some/workdir" {
			t.Fatalf("brand %s: prepareIdentity(no identity) = (%v, %q, %q), want (nil, \"\", unchanged workDir)",
				brand, idArgs, promptPrefix, workDir)
		}
		if err := cleanup(); err != nil {
			t.Fatalf("brand %s: cleanup() = %v, want nil", brand, err)
		}
	}
}

func TestPrepareIdentityEmptyCodexIdentityWithBridge(t *testing.T) {
	dir := t.TempDir()
	bridge := []string{"--ignore-user-config", "-c", `mcp_servers.amadeus.url="http://127.0.0.1:4242"`}
	args, prefix, workDir, cleanup, err := prepareIdentity("codex", "", dir, bridge...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	})
	assertCodexInstructionArgs(t, args, codexBridgeSandboxNote)
	if prefix != "" || workDir != dir {
		t.Fatal("bridge instructions changed the prompt prefix or workdir")
	}
}

func TestPrepareIdentityClaudeAppendsSystemPrompt(t *testing.T) {
	idArgs, promptPrefix, workDir, cleanup, err := prepareIdentity("claude", "You are Amadeus.", "/repo")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"--append-system-prompt", "You are Amadeus."}
	if !equalSlices(idArgs, want) {
		t.Fatalf("idArgs = %v, want %v", idArgs, want)
	}
	if promptPrefix != "" {
		t.Fatalf("promptPrefix = %q, want \"\" (claude carries identity via a flag, not the prompt text)", promptPrefix)
	}
	if workDir != "/repo" {
		t.Fatalf("workDir = %q, want unchanged /repo", workDir)
	}
	if err := cleanup(); err != nil {
		t.Fatalf("cleanup() = %v, want nil (claude needs no temp file)", err)
	}
}

func assertCodexInstructionArgs(t *testing.T, args []string, wantIdentity string, wantSkipGitRepoCheck ...bool) {
	t.Helper()
	if len(args) < 2 || args[0] != "-c" {
		t.Fatalf("Codex identity args = %v, want -c developer_instructions=<TOML string>", args)
	}
	const keyPrefix = "developer_instructions="
	if !strings.HasPrefix(args[1], keyPrefix) {
		t.Fatalf("Codex identity config = %q, want %q prefix", args[1], keyPrefix)
	}
	var gotIdentity string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(args[1], keyPrefix)), &gotIdentity); err != nil {
		t.Fatalf("Codex identity config is not a valid quoted string: %v", err)
	}
	if gotIdentity != wantIdentity {
		t.Fatalf("Codex identity = %q, want %q", gotIdentity, wantIdentity)
	}
	wantSkip := len(wantSkipGitRepoCheck) > 0 && wantSkipGitRepoCheck[0]
	gotSkip := false
	for _, arg := range args[2:] {
		if arg == "--skip-git-repo-check" {
			gotSkip = true
		}
	}
	if gotSkip != wantSkip {
		t.Fatalf("--skip-git-repo-check present = %t, want %t (args %v)", gotSkip, wantSkip, args)
	}
	if len(args) != 2+boolInt(wantSkip) {
		t.Fatalf("Codex identity args = %v, want no unrelated args", args)
	}
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func TestPrepareIdentityCodexPreservesExistingAgentsFile(t *testing.T) {
	dir := t.TempDir()
	identity := "You are Coder.\nKeep \"quoted\" text intact."
	agentsPath := filepath.Join(dir, "AGENTS.md")
	existing := []byte("# Repository rules\r\nDo not replace these bytes.\n")
	if err := os.WriteFile(agentsPath, existing, 0o600); err != nil {
		t.Fatalf("write existing AGENTS.md: %v", err)
	}

	idArgs, promptPrefix, workDir, cleanup, err := prepareIdentity("codex", identity, dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	assertCodexInstructionArgs(t, idArgs, identity)
	if promptPrefix != "" {
		t.Fatalf("promptPrefix = %q, want empty because Codex identity uses developer_instructions", promptPrefix)
	}
	if workDir != dir {
		t.Fatalf("workDir = %q, want the given workDir %q unchanged", workDir, dir)
	}
	got, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatalf("read existing AGENTS.md: %v", err)
	}
	if string(got) != string(existing) {
		t.Fatalf("AGENTS.md changed during prepareIdentity: got %q, want exact original bytes %q", got, existing)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read workDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "AGENTS.md" {
		t.Fatalf("workDir entries = %v, want only the pre-existing AGENTS.md", entries)
	}
	if err := cleanup(); err != nil {
		t.Fatalf("cleanup() = %v, want nil", err)
	}
	got, err = os.ReadFile(agentsPath)
	if err != nil {
		t.Fatalf("read existing AGENTS.md after cleanup: %v", err)
	}
	if string(got) != string(existing) {
		t.Fatalf("cleanup changed AGENTS.md: got %q, want exact original bytes %q", got, existing)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("cleanup() removed the caller's own workDir %q, it should not have: %v", dir, err)
	}
}

func TestPrepareIdentityCodexDoesNotCreateFileInExistingWorkDir(t *testing.T) {
	dir := t.TempDir()
	identity := "You are Coder."
	idArgs, promptPrefix, workDir, cleanup, err := prepareIdentity("codex", identity, dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	assertCodexInstructionArgs(t, idArgs, identity)
	if promptPrefix != "" {
		t.Fatalf("promptPrefix = %q, want empty", promptPrefix)
	}
	if workDir != dir {
		t.Fatalf("workDir = %q, want unchanged %q", workDir, dir)
	}
	if _, err := os.Stat(filepath.Join(dir, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("AGENTS.md stat error = %v, want file to remain absent", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read workDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("workDir entries = %v, want no files created", entries)
	}
	if err := cleanup(); err != nil {
		t.Fatalf("cleanup() = %v, want nil", err)
	}
	entries, err = os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read workDir after cleanup: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("workDir entries after cleanup = %v, want no files created", entries)
	}
}

func TestPrepareIdentityCodexCreatesTempDirForEmptyWorkDir(t *testing.T) {
	identity := "You are Amadeus."
	idArgs, promptPrefix, workDir, cleanup, err := prepareIdentity("codex", identity, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	assertCodexInstructionArgs(t, idArgs, identity, true)
	if promptPrefix != "" {
		t.Fatalf("promptPrefix = %q, want empty", promptPrefix)
	}
	if workDir == "" {
		t.Fatal("workDir is empty, want a fresh temp directory")
	}
	entries, err := os.ReadDir(workDir)
	if err != nil {
		t.Fatalf("read temp workDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("temp workDir entries = %v, want no identity file", entries)
	}
	if err := cleanup(); err != nil {
		t.Fatalf("cleanup() = %v, want nil", err)
	}
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Fatalf("cleanup() did not remove the temp dir %q", workDir)
	}
}

func TestPrepareIdentityCodexUsesConfigArgsInBlockingAndStreamCalls(t *testing.T) {
	identity := "You are Coder."
	idArgs, _, _, cleanup, err := prepareIdentity("codex", identity, "/repo")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() {
		if err := cleanup(); err != nil {
			t.Errorf("cleanup() = %v, want nil", err)
		}
	}()

	blockingArgs := buildArgs(accounts.Account{Brand: "codex"}, "do work", idArgs)
	wantBlockingArgs := []string{"exec", "--json", "-c", `developer_instructions="You are Coder."`, "--", "do work"}
	if !equalSlices(blockingArgs, wantBlockingArgs) {
		t.Fatalf("blocking args = %v, want %v", blockingArgs, wantBlockingArgs)
	}

	streamArgs := buildStreamArgs(context.Background(), accounts.Account{Brand: "codex"}, "do work", idArgs, "")
	wantStreamArgs := []string{"exec", "--json", "-c", "model_reasoning_summary=detailed", "-c", `developer_instructions="You are Coder."`, "--", "do work"}
	if !equalSlices(streamArgs, wantStreamArgs) {
		t.Fatalf("stream args = %v, want %v", streamArgs, wantStreamArgs)
	}

	resumeArgs := buildStreamArgs(context.Background(), accounts.Account{Brand: "codex"}, "do work", idArgs, "thread-1")
	wantResumeArgs := []string{"exec", "--json", "-c", "model_reasoning_summary=detailed", "-c", `developer_instructions="You are Coder."`, "resume", "thread-1", "--", "do work"}
	if !equalSlices(resumeArgs, wantResumeArgs) {
		t.Fatalf("resume args = %v, want %v", resumeArgs, wantResumeArgs)
	}
}

// TestPrepareIdentityOllamaPrependsPrompt covers the brands with no
// system-prompt mechanism of any kind (confirmed against `ollama run
// --help`) - identity has to ride along in the prompt text itself, clearly
// delimited from the real user prompt so a caller that concatenates
// promptPrefix+prompt gets a coherent result.
func TestPrepareIdentityOllamaPrependsPrompt(t *testing.T) {
	for _, brand := range []string{"ollama", "some-future-local-brand"} {
		idArgs, promptPrefix, workDir, cleanup, err := prepareIdentity(brand, "You are Librarian.", "/repo")
		if err != nil {
			t.Fatalf("brand %s: unexpected error: %v", brand, err)
		}
		if idArgs != nil {
			t.Fatalf("brand %s: idArgs = %v, want nil", brand, idArgs)
		}
		if !strings.HasPrefix(promptPrefix, "You are Librarian.") {
			t.Fatalf("brand %s: promptPrefix = %q, want it to start with the identity text", brand, promptPrefix)
		}
		if workDir != "/repo" {
			t.Fatalf("brand %s: workDir = %q, want unchanged /repo", brand, workDir)
		}
		if err := cleanup(); err != nil {
			t.Fatalf("brand %s: cleanup() = %v, want nil", brand, err)
		}
	}
}

func TestPrepareIdentityUsesComposedProfileForEveryCLIKind(t *testing.T) {
	identity := agents.ComposeIdentity(
		agents.Agent{Name: "Reviewer", Persona: "Careful and direct."},
		agents.UserProfile{
			FullName: "Ada Example", Nickname: "Ada", Instructions: "Use concise answers.",
			ProjectName: "Review project", ProjectInstructions: "Follow this project's review rules.",
		},
	)
	projectBlock := "Project instructions (from the Amadeus project \"Review project\"):\nFollow this project's review rules."
	if !strings.Contains(identity, projectBlock) || strings.Index(identity, "User's instructions for Amadeus") > strings.Index(identity, projectBlock) {
		t.Fatalf("composed identity did not append project context after the profile: %q", identity)
	}
	claudeArgs, claudePrefix, _, claudeCleanup, err := prepareIdentity("claude", identity, "/repo")
	if err != nil {
		t.Fatalf("prepareIdentity(claude): %v", err)
	}
	if !equalSlices(claudeArgs, []string{"--append-system-prompt", identity}) || claudePrefix != "" {
		t.Fatalf("Claude identity = (%v, %q), want composed system prompt flag", claudeArgs, claudePrefix)
	}
	if err := claudeCleanup(); err != nil {
		t.Fatalf("Claude cleanup: %v", err)
	}

	codexArgs, codexPrefix, _, codexCleanup, err := prepareIdentity("codex", identity, "/repo")
	if err != nil {
		t.Fatalf("prepareIdentity(codex): %v", err)
	}
	assertCodexInstructionArgs(t, codexArgs, identity)
	if codexPrefix != "" {
		t.Fatalf("Codex prompt prefix = %q, want empty", codexPrefix)
	}
	if err := codexCleanup(); err != nil {
		t.Fatalf("Codex cleanup: %v", err)
	}

	ollamaArgs, ollamaPrefix, _, ollamaCleanup, err := prepareIdentity("ollama", identity, "/repo")
	if err != nil {
		t.Fatalf("prepareIdentity(ollama): %v", err)
	}
	if ollamaArgs != nil || !strings.HasPrefix(ollamaPrefix, identity+"\n\n---\n\n") {
		t.Fatalf("Ollama identity = (%v, %q), want composed delimited prompt prefix", ollamaArgs, ollamaPrefix)
	}
	if err := ollamaCleanup(); err != nil {
		t.Fatalf("Ollama cleanup: %v", err)
	}

	profileOnly := agents.ComposeIdentity(agents.Agent{}, agents.UserProfile{Nickname: "Ada"})
	args, promptPrefix, _, cleanup, err := prepareIdentity("codex", profileOnly, "")
	if err != nil {
		t.Fatalf("prepareIdentity(profile-only Codex): %v", err)
	}
	assertCodexInstructionArgs(t, args, profileOnly, true)
	if promptPrefix != "" {
		t.Fatalf("profile-only Codex prefix = %q, want empty", promptPrefix)
	}
	if err := cleanup(); err != nil {
		t.Fatalf("profile-only Codex cleanup: %v", err)
	}
}

func TestPrepareIdentityBridgeSandboxNote(t *testing.T) {
	identity := "You are Coder.\nKeep \"quoted\" text intact."
	bridge := []string{"--ignore-user-config", "-c", `mcp_servers.amadeus.url="http://127.0.0.1:4242"`}
	for _, tc := range []struct {
		name, brand string
		args        []string
		wantNote    bool
	}{
		{"bridged Codex", "codex", bridge, true},
		{"plain Codex", "codex", nil, false},
		{"Claude with bridge args", "claude", bridge, false},
		{"Ollama with bridge args", "ollama", bridge, false},
		{"Codex sandbox alone", "codex", []string{"-c", `sandbox_mode="read-only"`, "-c", `approval_policy="never"`}, false},
		{"Codex empty bridge", "codex", []string{"-c", `mcp_servers.amadeus.url=""`}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, prefix, _, cleanup, err := prepareIdentity(tc.brand, identity, t.TempDir(), tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := cleanup(); err != nil {
					t.Error(err)
				}
			})
			want := identity
			if tc.wantNote {
				want += "\n\n" + codexBridgeSandboxNote
			}
			switch tc.brand {
			case "codex":
				assertCodexInstructionArgs(t, args, want)
			case "claude":
				if !equalSlices(args, []string{"--append-system-prompt", want}) {
					t.Fatal("Claude identity changed")
				}
			default:
				if prefix != want+"\n\n---\n\n" {
					t.Fatal("fallback identity changed")
				}
			}
		})
	}
	if len(strings.Split(codexBridgeSandboxNote, "\n")) > 6 {
		t.Fatal("bridge note exceeds six lines")
	}
}
