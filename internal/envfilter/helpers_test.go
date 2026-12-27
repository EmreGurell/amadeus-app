package envfilter_test

import (
	"strings"
	"testing"

	"amadeus/internal/envfilter"
)

func TestHelperEnvironDropsGatewaySecrets(t *testing.T) {
	t.Setenv("AMADEUS_GATEWAY_TOKEN", "fake-gateway-token")
	t.Setenv("AMADEUS_TASKS_TOKEN", "fake-tasks-token")
	t.Setenv("GITHUB_TOKEN", "fake-user-token")
	t.Cleanup(func() { envfilter.Configure(envfilter.Scrub, nil) })
	envfilter.Configure(envfilter.Scrub, nil)

	joined := strings.Join(envfilter.HelperEnviron(), "\n")
	if strings.Contains(joined, "AMADEUS_GATEWAY_TOKEN=") || strings.Contains(joined, "AMADEUS_TASKS_TOKEN=") {
		t.Fatal("a helper process would receive the gateway's credentials")
	}
	if !strings.Contains(joined, "GITHUB_TOKEN=") {
		t.Fatal("the user's own variables must stay for git and friends")
	}
}
