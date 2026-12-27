package main

import (
	"strings"
	"testing"

	"amadeus/internal/envfilter"
	"amadeus/internal/harness/sandbox"
)

func TestResolveBashSandboxDefaultsToOffAndDeny(t *testing.T) {
	cfg, err := resolveBashSandbox("", "", envFrom(nil))
	if err != nil || cfg.Mode != sandbox.Off || cfg.Keychain != sandbox.KeychainDeny {
		t.Fatalf("got %+v, %v; want off + deny", cfg, err)
	}
}

func TestResolveBashSandboxFlagBeatsEnvironment(t *testing.T) {
	env := envFrom(map[string]string{"AMADEUS_BASH_SANDBOX": "strict", "AMADEUS_BASH_SANDBOX_KEYCHAIN": "allow"})
	cfg, err := resolveBashSandbox("auto", "", env)
	if err != nil || cfg.Mode != sandbox.Auto || cfg.Keychain != sandbox.KeychainAllow {
		t.Fatalf("flag must win for the mode, environment fill the rest: %+v, %v", cfg, err)
	}
	cfg, err = resolveBashSandbox("", "deny", env)
	if err != nil || cfg.Mode != sandbox.Strict || cfg.Keychain != sandbox.KeychainDeny {
		t.Fatalf("environment fallback and flag: %+v, %v", cfg, err)
	}
}

func TestResolveBashSandboxRejectsBadInput(t *testing.T) {
	for _, tc := range [][2]string{{"on", ""}, {"", "maybe"}, {"STRICTLY", ""}} {
		if _, err := resolveBashSandbox(tc[0], tc[1], envFrom(nil)); err == nil {
			t.Errorf("resolveBashSandbox(%q, %q) accepted bad input", tc[0], tc[1])
		}
	}
}

func TestBashSandboxStartupLine(t *testing.T) {
	restore := sandbox.SetProbeForTest(func() (bool, string) { return false, "sandbox-exec is missing" })
	defer restore()
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}) })

	sandbox.Configure(sandbox.Config{Mode: sandbox.Off})
	// Off writes nothing new to the startup log (review round 1: a gateway that
	// never turned the sandbox on keeps its log as it was).
	if line := bashSandboxStartupLine(); line != "" {
		t.Errorf("off: %q, want no line", line)
	}
	sandbox.Configure(sandbox.Config{Mode: sandbox.Auto})
	line := bashSandboxStartupLine()
	for _, want := range []string{"WARNING", "auto", "unavailable", "WITHOUT", "sandbox-exec is missing"} {
		if !strings.Contains(line, want) {
			t.Errorf("auto+unavailable line lacks %q: %q", want, line)
		}
	}
	sandbox.Configure(sandbox.Config{Mode: sandbox.Strict})
	line = bashSandboxStartupLine()
	for _, want := range []string{"strict", "unavailable", "will NOT run"} {
		if !strings.Contains(line, want) {
			t.Errorf("strict+unavailable line lacks %q: %q", want, line)
		}
	}
	restore()
	defer sandbox.SetProbeForTest(func() (bool, string) { return true, "" })()
	sandbox.Configure(sandbox.Config{Mode: sandbox.Auto, Keychain: sandbox.KeychainAllow})
	if line := bashSandboxStartupLine(); line != "gateway: bash sandbox: auto, active, keychain: allow" {
		t.Errorf("auto+available: %q", line)
	}
}

func TestBashSandboxOffByDefaultInTheGatewayFlags(t *testing.T) {
	// A gateway started with no flag and no environment never wraps a command.
	// It probes once at start, in every mode (H5.2e), so that a switch to auto
	// needs no restart.
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}) })
	probed := 0
	defer sandbox.SetProbeForTest(func() (bool, string) { probed++; return true, "" })()
	cfg, err := resolveBashSandbox("", "", envFrom(nil))
	if err != nil {
		t.Fatal(err)
	}
	sandbox.Configure(cfg)
	if st, _ := sandbox.Status(); st != sandbox.StateOff || probed != 1 {
		t.Fatalf("default is not off: state %q, probed %d times", st, probed)
	}
}

func TestBashSandboxRefusesToStartWithTheInheritedEnvironment(t *testing.T) {
	for _, mode := range []sandbox.Mode{sandbox.Auto, sandbox.Strict} {
		err := checkBashSandboxEnv(sandbox.Config{Mode: mode}, envfilter.Inherit)
		if err == nil {
			t.Fatalf("-bash-sandbox=%s with -bash-env=inherit must not start", mode)
		}
		for _, want := range []string{"-bash-sandbox", "-bash-env=inherit", "birlikte", "together"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the error lacks %q: %v", want, err)
			}
		}
	}
	for _, env := range []envfilter.Mode{envfilter.Scrub, envfilter.Allowlist} {
		if err := checkBashSandboxEnv(sandbox.Config{Mode: sandbox.Strict}, env); err != nil {
			t.Errorf("strict with %v: %v", env, err)
		}
	}
	// Off keeps every old combination working.
	if err := checkBashSandboxEnv(sandbox.Config{Mode: sandbox.Off}, envfilter.Inherit); err != nil {
		t.Errorf("off with inherit: %v", err)
	}
}
