package main

import (
	"path/filepath"
	"strings"
)

const (
	computerEnv    = "AMADEUS_COMPUTER"
	computerDirEnv = "AMADEUS_COMPUTER_DIR"
)

// computerEnabled is the single switch of the Computer tools (H9.1g): the
// -computer flag or AMADEUS_COMPUTER=1. Off by default, fixed for the gateway's
// lifetime.
func computerEnabled(flagValue bool, getenv func(string) string) bool {
	return flagValue || envTruthy(getenv(computerEnv))
}

// computerDirSetting is their managed directory: -computer-dir, else
// AMADEUS_COMPUTER_DIR, else ~/.amadeus/computer. Empty when none can be named.
func computerDirSetting(flagValue string, getenv func(string) string, home string) string {
	for _, v := range []string{flagValue, getenv(computerDirEnv)} {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".amadeus", "computer")
}
