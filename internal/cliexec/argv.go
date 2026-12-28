package cliexec

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"

	"amadeus/internal/gwtemp"
)

// shortArgv: a Windows command line ends at 32767 characters, which one pasted
// text or an agent's instructions can pass. Elsewhere the limit is far away.
// A variable only for the tests.
var shortArgv = runtime.GOOS == "windows"

// shortenArgv moves the long texts of a claude or codex command off its
// arguments: the prompt to stdin, Claude's instructions to a private file,
// which cleanup deletes.
func shortenArgv(cmd *exec.Cmd, brand, prompt string) (cleanup func(), err error) {
	cleanup = func() {}
	if !shortArgv {
		return cleanup, nil
	}
	last := len(cmd.Args) - 1
	switch brand {
	case "codex":
		if last > 1 && cmd.Args[last-1] == "--" && cmd.Args[last] == prompt {
			cmd.Args[last] = "-"
			cmd.Stdin = strings.NewReader(prompt)
		}
	case "claude":
		if last > 1 && cmd.Args[1] == "-p" && cmd.Args[2] == prompt {
			cmd.Args = slices.Delete(cmd.Args, 2, 3)
			cmd.Stdin = strings.NewReader(prompt)
		}
		i := slices.Index(cmd.Args, "--append-system-prompt")
		if i < 0 || i+1 >= len(cmd.Args) {
			return cleanup, nil
		}
		dir, err := gwtemp.Dir()
		if err != nil {
			return cleanup, fmt.Errorf("cliexec: instructions file: %w", err)
		}
		file, err := os.CreateTemp(dir, "amadeus-claude-identity-*")
		if err != nil {
			return cleanup, fmt.Errorf("cliexec: instructions file: %w", err)
		}
		cleanup = func() { _ = os.Remove(file.Name()) }
		_, err = file.WriteString(cmd.Args[i+1])
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			cleanup()
			return func() {}, fmt.Errorf("cliexec: instructions file: %w", err)
		}
		cmd.Args[i], cmd.Args[i+1] = "--append-system-prompt-file", file.Name()
	}
	return cleanup, nil
}
