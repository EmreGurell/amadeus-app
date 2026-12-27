//go:build !windows

package tools

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"

	"amadeus/internal/callerenv"
	"amadeus/internal/envfilter"
)

// Fake values only: a test must never print a real credential.
func setFakeGatewayEnv(t *testing.T) {
	t.Helper()
	t.Setenv("AMADEUS_GATEWAY_TOKEN", "fake-gateway-token")
	t.Setenv("AMADEUS_TASKS_TOKEN", "fake-tasks-token")
	t.Setenv("AMADEUS_FOO_SECRET", "fake-foo-secret")
	t.Setenv("AMADEUS_APNS_KEY_PATH", "/fake/AuthKey.p8")
	t.Setenv("OPENAI_API_KEY", "fake-openai-key")
	t.Setenv("AMADEUS_SESSION_ID", "inherited-from-the-gateway")
	t.Setenv("RANDOM_APP_VAR", "fake-app-var")
	t.Setenv("GOFLAGS", "-count=1")
}

func envNamesOf(output string) map[string]bool {
	names := map[string]bool{}
	for _, line := range strings.Split(output, "\n") {
		if i := strings.IndexByte(line, '='); i > 0 {
			names[line[:i]] = true
		}
	}
	return names
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func bashEnvOutput(t *testing.T) string {
	t.Helper()
	w, _ := newTestWorkdir(t)
	input, _ := json.Marshal(map[string]any{"command": "env"})
	res := NewBash(w).Execute(callerenv.WithSession(context.Background(), "sess-7"), input)
	if res.IsError {
		t.Fatalf("env failed: %s", res.Output)
	}
	return res.Output
}

func TestBashScrubDropsGatewaySecretsKeepsTheRest(t *testing.T) {
	setFakeGatewayEnv(t)
	envfilter.Configure(envfilter.Scrub, nil)
	t.Cleanup(func() { envfilter.Configure(envfilter.Scrub, nil) })

	out := bashEnvOutput(t)
	got := envNamesOf(out)
	for _, gone := range []string{"AMADEUS_GATEWAY_TOKEN", "AMADEUS_TASKS_TOKEN", "AMADEUS_FOO_SECRET", "AMADEUS_APNS_KEY_PATH"} {
		if got[gone] {
			t.Errorf("%s reached the command", gone)
		}
	}
	for _, kept := range []string{"PATH", "HOME", "OPENAI_API_KEY", "AMADEUS_SESSION_ID", "RANDOM_APP_VAR"} {
		if !got[kept] {
			t.Errorf("%s did not reach the command", kept)
		}
	}
	if !strings.Contains(out, "AMADEUS_SESSION_ID=sess-7") {
		t.Error("the session id must be the session's own, not the gateway's")
	}
	if strings.Contains(out, "fake-gateway-token") || strings.Contains(out, "fake-tasks-token") {
		t.Error("a secret value reached the command")
	}
}

func TestBashAllowlistPassesOnlyListedAndExtra(t *testing.T) {
	setFakeGatewayEnv(t)
	envfilter.Configure(envfilter.Allowlist, []string{"RANDOM_APP_VAR"})
	t.Cleanup(func() { envfilter.Configure(envfilter.Scrub, nil) })

	got := envNamesOf(bashEnvOutput(t))
	for _, gone := range []string{"AMADEUS_GATEWAY_TOKEN", "AMADEUS_TASKS_TOKEN", "OPENAI_API_KEY", "AMADEUS_FOO_SECRET"} {
		if got[gone] {
			t.Errorf("%s reached the command in allowlist mode", gone)
		}
	}
	for _, kept := range []string{"PATH", "HOME", "GOFLAGS", "RANDOM_APP_VAR", "AMADEUS_SESSION_ID"} {
		if !got[kept] {
			t.Errorf("%s did not reach the command; got %v", kept, sortedKeys(got))
		}
	}
}

func TestBashInheritKeepsTheWholeEnvironment(t *testing.T) {
	setFakeGatewayEnv(t)
	envfilter.Configure(envfilter.Inherit, nil)
	t.Cleanup(func() { envfilter.Configure(envfilter.Scrub, nil) })

	got := envNamesOf(bashEnvOutput(t))
	for _, kept := range []string{"AMADEUS_GATEWAY_TOKEN", "AMADEUS_TASKS_TOKEN", "AMADEUS_FOO_SECRET", "OPENAI_API_KEY", "RANDOM_APP_VAR"} {
		if !got[kept] {
			t.Errorf("inherit dropped %s", kept)
		}
	}
}

func TestBashCommandEnvEqualsCallerenvOverTheFullEnvironmentWhenInheriting(t *testing.T) {
	setFakeGatewayEnv(t)
	envfilter.Configure(envfilter.Inherit, nil)
	t.Cleanup(func() { envfilter.Configure(envfilter.Scrub, nil) })

	w, _ := newTestWorkdir(t)
	ctx := callerenv.WithSession(context.Background(), "sess-9")
	cmd, err := NewBash(w).(*bashTool).command(ctx, "true", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	want := callerenv.Append(ctx, os.Environ())
	if strings.Join(cmd.Env, "\x00") != strings.Join(want, "\x00") {
		t.Fatal("inherit mode must reproduce the old environment exactly")
	}
}

func TestBashBackgroundJobGetsTheSameFilteredEnvironment(t *testing.T) {
	setFakeGatewayEnv(t)
	envfilter.Configure(envfilter.Scrub, nil)
	t.Cleanup(func() { envfilter.Configure(envfilter.Scrub, nil) })

	s := newJobSession(t, newJobManager(t, JobLimits{}), nil, "env")
	res := s.call(ToolBash, map[string]any{"command": "env; echo bitti", "run_in_background": true})
	if res.IsError {
		t.Fatalf("background start: %s", res.Output)
	}
	id := jobIDOf(t, res.Output)
	mon := s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 600000})
	if mon.IsError {
		t.Fatalf("Monitor: %s", mon.Output)
	}
	got := envNamesOf(mon.Output)
	for _, gone := range []string{"AMADEUS_GATEWAY_TOKEN", "AMADEUS_TASKS_TOKEN", "AMADEUS_FOO_SECRET", "AMADEUS_APNS_KEY_PATH"} {
		if got[gone] {
			t.Errorf("%s reached the background job", gone)
		}
	}
	for _, kept := range []string{"PATH", "HOME", "OPENAI_API_KEY"} {
		if !got[kept] {
			t.Errorf("%s did not reach the background job", kept)
		}
	}
}
