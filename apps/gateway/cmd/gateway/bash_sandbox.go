package main

import (
	"fmt"
	"strings"

	"amadeus/internal/harness/sandbox"
)

const (
	bashSandboxEnv         = "AMADEUS_BASH_SANDBOX"
	bashSandboxKeychainEnv = "AMADEUS_BASH_SANDBOX_KEYCHAIN"
)

// resolveBashSandbox reads -bash-sandbox and -bash-sandbox-keychain, each
// falling back to its environment variable. The default is off, the keychain
// setting deny (it only matters when the sandbox is on).
func resolveBashSandbox(modeFlag, keychainFlag string, getenv func(string) string) (sandbox.Config, error) {
	if strings.TrimSpace(modeFlag) == "" {
		modeFlag = getenv(bashSandboxEnv)
	}
	if strings.TrimSpace(keychainFlag) == "" {
		keychainFlag = getenv(bashSandboxKeychainEnv)
	}
	mode, err := sandbox.ParseMode(modeFlag)
	if err != nil {
		return sandbox.Config{}, fmt.Errorf("-bash-sandbox: %w", err)
	}
	keychain, err := sandbox.ParseKeychain(keychainFlag)
	if err != nil {
		return sandbox.Config{}, fmt.Errorf("-bash-sandbox-keychain: %w", err)
	}
	return sandbox.Config{Mode: mode, Keychain: keychain}, nil
}

// bashSandboxStartupLine is the one startup log line (empty when off). With the sandbox wanted
// but not buildable it says so loudly: auto then runs commands without it, and
// that must never be silent.
func bashSandboxStartupLine() string {
	cfg := sandbox.Current()
	state, why := sandbox.Status()
	switch state {
	case sandbox.StateOff:
		// Off adds nothing to the log: a gateway that never turned the sandbox
		// on logs exactly what it did before.
		return ""
	case sandbox.StateUnavailable:
		if cfg.Mode == sandbox.Strict {
			return fmt.Sprintf("gateway: bash sandbox: strict but unavailable (%s); Bash commands will NOT run", why)
		}
		return fmt.Sprintf("gateway: WARNING bash sandbox: auto but unavailable (%s); Bash commands run WITHOUT the sandbox", why)
	}
	return fmt.Sprintf("gateway: bash sandbox: %s, active, keychain: %s", cfg.Mode, keychainName(cfg.Keychain))
}

func keychainName(k sandbox.Keychain) string {
	if k == sandbox.KeychainAllow {
		return "allow"
	}
	return "deny"
}
