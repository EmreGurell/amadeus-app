package httpapi

import (
	"strings"
	"testing"
)

// Git helpers the gateway starts for itself must not receive its credentials (H5.2a).
func TestGitHelperEnvironmentsDropGatewaySecrets(t *testing.T) {
	t.Setenv("AMADEUS_GATEWAY_TOKEN", "fake-gateway-token")
	t.Setenv("AMADEUS_TASKS_TOKEN", "fake-tasks-token")
	t.Setenv("GITHUB_TOKEN", "fake-user-token")
	for name, env := range map[string][]string{
		"project checkout": projectGitNonInteractiveEnv(),
		"project commit":   gitPromptDisabledEnvironment(),
	} {
		joined := strings.Join(env, "\n")
		if strings.Contains(joined, "AMADEUS_GATEWAY_TOKEN=") || strings.Contains(joined, "AMADEUS_TASKS_TOKEN=") {
			t.Errorf("%s: gateway credentials reached the git process", name)
		}
		if !strings.Contains(joined, "GITHUB_TOKEN=") || !strings.Contains(joined, "GIT_TERMINAL_PROMPT=0") {
			t.Errorf("%s: the user's variables or the prompt switch are missing", name)
		}
	}
}
