package envfilter

import (
	"context"
	"os/exec"
)

// Command is exec.Command with the helper environment already set, so a child
// the gateway starts for its own work never inherits the gateway's credentials.
// Callers that need extra variables append to cmd.Env.
func Command(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Env = HelperEnviron()
	return cmd
}

// CommandContext is exec.CommandContext with the helper environment set.
func CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = HelperEnviron()
	return cmd
}
