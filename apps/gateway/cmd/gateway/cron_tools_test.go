package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// H7.2a: -cron-tools needs the dashboard client.
func TestApplyCronTools(t *testing.T) {
	withDashboard := func() bool {
		deps := buildHarnessDeps(t.TempDir(), "", "", "http://127.0.0.1:3100", "tok", nil, nil, nil, nil, 0, 0, "")
		applyCronTools(deps, false, "desktop", nil)
		return deps.Automations != nil
	}
	if withDashboard() {
		t.Fatal("automations client set with the switch off")
	}

	deps := buildHarnessDeps(t.TempDir(), "", "", "http://127.0.0.1:3100", "tok", nil, nil, nil, nil, 0, 0, "")
	applyCronTools(deps, true, "desktop", nil)
	if deps.Automations == nil {
		t.Fatal("switch on with a dashboard, no client")
	}

	// No dashboard address: the app-control client is not built, so CronList
	// has nowhere to read from and is not registered at all.
	bare := buildHarnessDeps(t.TempDir(), "", "", "", "", nil, nil, nil, nil, 0, 0, "")
	applyCronTools(bare, true, "desktop", nil)
	if bare.Automations != nil {
		t.Fatal("client set with no dashboard address")
	}

	applyCronTools(nil, true, "desktop", nil) // no harness at all: nothing to do, no panic
}

// H3: the switch on with nothing to reach the dashboard through is said once
// at startup; with it off, or with a client, nothing is said.
func TestApplyCronToolsSaysWhenTheSwitchIsOnButTheToolsAreNot(t *testing.T) {
	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }

	bare := buildHarnessDeps(t.TempDir(), "", "", "", "", nil, nil, nil, nil, 0, 0, "")
	applyCronTools(bare, true, "desktop", logf)
	if len(lines) != 1 || !strings.Contains(lines[0], "-cron-tools") || !strings.Contains(lines[0], "adres") {
		t.Fatalf("on without a dashboard address: %q", lines)
	}

	lines = nil
	applyCronTools(bare, false, "desktop", logf)
	withClient := buildHarnessDeps(t.TempDir(), "", "", "http://127.0.0.1:3100", "tok", nil, nil, nil, nil, 0, 0, "")
	applyCronTools(withClient, true, "desktop", logf)
	if len(lines) != 0 {
		t.Fatalf("said something it should not: %q", lines)
	}
}

// -cron-tools is on by default since the live try; -cron-tools=false turns it off.
func TestCronToolsFlagDefaultsOn(t *testing.T) {
	if !cronToolsDefault {
		t.Fatal("-cron-tools must default to true")
	}
}

// H7.2b: a rule made in a chat runs where the chat's gateway is, so the host
// knows the runner kind; the zone is the gateway's own only on a desktop one.
func TestApplyCronToolsRunnerAndZone(t *testing.T) {
	deps := buildHarnessDeps(t.TempDir(), "", "", "http://127.0.0.1:3100", "tok", nil, nil, nil, nil, 0, 0, "")
	applyCronTools(deps, true, "server", nil)
	if deps.AutomationRunner != "server" || deps.AutomationTimezone != "" {
		t.Fatalf("server: %q %q", deps.AutomationRunner, deps.AutomationTimezone)
	}
	deps = buildHarnessDeps(t.TempDir(), "", "", "http://127.0.0.1:3100", "tok", nil, nil, nil, nil, 0, 0, "")
	applyCronTools(deps, true, "desktop", nil)
	if deps.AutomationRunner != "desktop" {
		t.Fatalf("desktop: %q", deps.AutomationRunner)
	}
	// Anything else is not a kind a rule can run on: the safe reading is the
	// Mac, which the card says plainly.
	deps = buildHarnessDeps(t.TempDir(), "", "", "http://127.0.0.1:3100", "tok", nil, nil, nil, nil, 0, 0, "")
	applyCronTools(deps, true, "", nil)
	if deps.AutomationRunner != "desktop" {
		t.Fatalf("empty kind: %q", deps.AutomationRunner)
	}
}

func TestGatewayZoneName(t *testing.T) {
	link := func(target string) func(string) (string, error) {
		return func(string) (string, error) { return target, nil }
	}
	noLink := func(string) (string, error) { return "", os.ErrNotExist }
	cases := []struct {
		name, env string
		readlink  func(string) (string, error)
		want      string
	}{
		{"env wins", "Europe/Istanbul", link("/usr/share/zoneinfo/America/New_York"), "Europe/Istanbul"},
		{"env with a leading colon", ":Europe/Istanbul", noLink, "Europe/Istanbul"},
		{"macOS link", "", link("/var/db/timezone/zoneinfo/Europe/Istanbul"), "Europe/Istanbul"},
		{"linux link", "", link("/usr/share/zoneinfo/Europe/Berlin"), "Europe/Berlin"},
		{"unknown env zone falls through to the link", "Mars/Base", link("/usr/share/zoneinfo/Europe/Berlin"), "Europe/Berlin"},
		{"nothing known", "", noLink, ""},
		{"a link that is no zone", "", link("/etc/something/else"), ""},
		{"Local is not a name", "Local", noLink, ""},
	}
	for _, c := range cases {
		if got := gatewayZoneName(c.env, c.readlink); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
