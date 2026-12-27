package main

import (
	"fmt"

	"amadeus/internal/gwtemp"
	"amadeus/internal/harness/sandbox"
)

// setupPrivateTemp makes the gateway's private scratch directory and sweeps the
// ones dead gateways left. It runs in EVERY sandbox mode, off included: the
// bridge's MCP configuration and the other scratch files go there whether or not
// the cage is on, and a gateway restarted often must not pile up directories.
//
// An unusable $TMPDIR does not stop the gateway; gwtemp logs one line and the
// system temp directory takes over. Only strict with a cage that can be built is
// an error: there a scratch file outside the private directory is unprotected.
// The returned function removes the directory on a clean shutdown.
func setupPrivateTemp(cfg sandbox.Config) (func(), error) {
	state, _ := sandbox.Status()
	strict := cfg.Mode == sandbox.Strict && state == sandbox.StateOn
	if _, err := gwtemp.Init(strict); err != nil {
		return nil, fmt.Errorf("private temp directory (-bash-sandbox=strict needs it): %w", err)
	}
	return gwtemp.Cleanup, nil
}
