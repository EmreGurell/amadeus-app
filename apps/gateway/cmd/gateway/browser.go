package main

import (
	"path/filepath"
	"strings"

	"amadeus/internal/browser"
)

const (
	browserEnv    = "AMADEUS_BROWSER"
	browserDirEnv = "AMADEUS_BROWSER_DIR"
)

// browserEnabled is the single switch of the Browser tool (H9.1a): the
// -browser flag or AMADEUS_BROWSER=1. Off by default, fixed for the gateway's
// lifetime.
func browserEnabled(flagValue bool, getenv func(string) string) bool {
	return flagValue || envTruthy(getenv(browserEnv))
}

// browserDirSetting is the managed directory of the browser: -browser-dir,
// else AMADEUS_BROWSER_DIR, else ~/.amadeus/browser. Empty when none can be named.
func browserDirSetting(flagValue string, getenv func(string) string, home string) string {
	for _, v := range []string{flagValue, getenv(browserDirEnv)} {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".amadeus", "browser")
}

// browserManifestWarning is the one log line for -browser without an installed
// browser; empty when it is there.
func browserManifestWarning(dir string) string {
	if _, err := browser.LoadManifest(dir); err != nil {
		return "gateway: -browser açık ama tarayıcı kurulu değil; Browser aracı \"Tarayıcı kurulu değil\" der (deploy/local/install-browser.sh ile kur)"
	}
	return ""
}
