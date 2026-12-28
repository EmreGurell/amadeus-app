package cliexec

import (
	"io"
	"os"
	"os/exec"
	"reflect"
	"testing"
)

func TestShortenArgvMovesTheLongTexts(t *testing.T) {
	was := shortArgv
	shortArgv = true
	defer func() { shortArgv = was }()

	codex := exec.Command("codex", buildCodexStreamArgs("uzun", nil, "id")...)
	if _, err := shortenArgv(codex, "codex", "uzun"); err != nil {
		t.Fatal(err)
	}
	if in, _ := io.ReadAll(codex.Stdin); string(in) != "uzun" || !reflect.DeepEqual(codex.Args[len(codex.Args)-3:], []string{"id", "--", "-"}) {
		t.Fatalf("%q %q", in, codex.Args)
	}

	claude := exec.Command("claude", "-p", "uzun", "--append-system-prompt", "kimlik", "--model", "x")
	cleanup, err := shortenArgv(claude, "claude", "uzun")
	if err != nil {
		t.Fatal(err)
	}
	if in, _ := io.ReadAll(claude.Stdin); string(in) != "uzun" || claude.Args[2] != "--append-system-prompt-file" || claude.Args[4] != "--model" {
		t.Fatalf("%q %q", in, claude.Args)
	}
	file := claude.Args[3]
	if text, _ := os.ReadFile(file); string(text) != "kimlik" {
		t.Fatalf("file: %q", text)
	}
	cleanup()
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("the instructions stay behind")
	}
}
