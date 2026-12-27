package main

import (
	"fmt"
	"strings"
	"testing"
)

// H8.2-4: -plugin-request is off by default and needs the dashboard client.
func TestPluginRequestSwitch(t *testing.T) {
	none := func(string) string { return "" }
	if pluginRequestEnabled(false, none) {
		t.Fatal("on by default")
	}
	if !pluginRequestEnabled(true, none) || !pluginRequestEnabled(false, func(k string) string {
		if k == "AMADEUS_PLUGIN_REQUEST" {
			return "1"
		}
		return ""
	}) {
		t.Fatal("flag or environment did not turn it on")
	}
	if pluginRequestEnabled(false, func(string) string { return "0" }) {
		t.Fatal("0 turned it on")
	}
}

func TestApplyPluginRequest(t *testing.T) {
	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }

	off := buildHarnessDeps(t.TempDir(), "", "", "http://127.0.0.1:3100", "tok", nil, nil, nil, nil, 0, 0, "")
	applyPluginRequest(off, false, logf)
	if off.PluginRequests != nil || len(lines) != 0 {
		t.Fatalf("switch off: %v %v", off.PluginRequests, lines)
	}

	on := buildHarnessDeps(t.TempDir(), "", "", "http://127.0.0.1:3100", "tok", nil, nil, nil, nil, 0, 0, "")
	applyPluginRequest(on, true, logf)
	if on.PluginRequests == nil || len(lines) != 0 {
		t.Fatalf("switch on with a dashboard: %v %v", on.PluginRequests, lines)
	}

	bare := buildHarnessDeps(t.TempDir(), "", "", "", "", nil, nil, nil, nil, 0, 0, "")
	applyPluginRequest(bare, true, logf)
	if bare.PluginRequests != nil || len(lines) != 1 || !strings.Contains(lines[0], "-plugin-request") {
		t.Fatalf("no dashboard address: %v %v", bare.PluginRequests, lines)
	}
	applyPluginRequest(nil, true, logf) // no harness at all: nothing to do, no panic
}

// -plugin-request is off by default.
func TestPluginRequestFlagDefaultsOff(t *testing.T) {
	if pluginRequestDefault {
		t.Fatal("-plugin-request must default to false")
	}
}
