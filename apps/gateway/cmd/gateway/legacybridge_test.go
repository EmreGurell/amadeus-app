package main

import (
	"testing"

	"amadeus/internal/bridgeauth"
	"amadeus/internal/harness/sandbox"
)

// The older Codex route (token in its environment) is allowed only while the
// cage is off, and the answer follows a mode switched at run time.
func TestLegacyBridgeRouteFollowsTheCageMode(t *testing.T) {
	old := sandbox.Current()
	t.Cleanup(func() { sandbox.Configure(old); bridgeauth.SetLegacyAllowed(nil) })
	bridgeauth.SetLegacyAllowed(legacyBridgeRouteAllowed)
	for mode, want := range map[sandbox.Mode]bool{sandbox.Off: true, sandbox.Auto: false, sandbox.Strict: false} {
		sandbox.SetMode(mode)
		if got := legacyBridgeRouteAllowed(); got != want {
			t.Errorf("mode %s: allowed = %v, want %v", mode, got, want)
		}
	}
}
