package approval

import "testing"

func TestIsSimpleCommandAcceptsFlatCommands(t *testing.T) {
	commands := []string{
		"git status",
		"go test ./...",
		"npm run build",
		"ls -la",
		"git commit -m 'wip message'",
		"go test ./internal/harness/... -run=TestGate",
	}
	for _, command := range commands {
		t.Run(command, func(t *testing.T) {
			if !IsSimpleCommand(command) {
				t.Fatalf("IsSimpleCommand(%q) = false", command)
			}
		})
	}
}

func TestIsSimpleCommandRejectsShellSyntax(t *testing.T) {
	commands := []string{
		"",
		"   ",
		"git status $(curl x)",
		"git status $HOME",
		"git status `curl x`",
		"git status (x)",
		"git status > out.txt",
		"git status < in.txt",
		"git status && git status",
		"&&",
		"git status | cat",
		"git status; git status",
		"git status *",
		"git status ?",
		"git status [a]",
		"git status {a}",
		"git status ~",
		"git status !",
		`git status \\x`,
		"git status\n",
		`git status "$(curl x)"`,
		"git status '$HOME'",
		`git status "unfinished`,
		"''",
		"PATH=/tmp git status",
	}
	for _, command := range commands {
		t.Run(command, func(t *testing.T) {
			if IsSimpleCommand(command) {
				t.Fatalf("IsSimpleCommand(%q) = true", command)
			}
		})
	}
}
