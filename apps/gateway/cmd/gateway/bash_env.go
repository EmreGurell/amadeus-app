package main

import (
	"fmt"
	"strings"

	"amadeus/internal/envfilter"
)

const (
	bashEnvEnv      = "AMADEUS_BASH_ENV"
	bashEnvAllowEnv = "AMADEUS_BASH_ENV_ALLOW"
)

// resolveBashEnv reads -bash-env / -bash-env-allow, each falling back to its
// environment variable, and validates them. The default is scrub. Names only
// mean something in allowlist mode, so giving them to another mode is an
// error rather than a silently ignored setting.
func resolveBashEnv(modeFlag, allowFlag string, getenv func(string) string) (envfilter.Mode, []string, error) {
	if strings.TrimSpace(modeFlag) == "" {
		modeFlag = getenv(bashEnvEnv)
	}
	if strings.TrimSpace(allowFlag) == "" {
		allowFlag = getenv(bashEnvAllowEnv)
	}
	mode, err := envfilter.ParseMode(modeFlag)
	if err != nil {
		return envfilter.Scrub, nil, err
	}
	var extra []string
	seen := map[string]bool{}
	for _, name := range strings.Split(allowFlag, ",") {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		extra = append(extra, name)
	}
	if err := envfilter.ValidateExtra(extra); err != nil {
		return envfilter.Scrub, nil, err
	}
	if len(extra) > 0 && mode != envfilter.Allowlist {
		return envfilter.Scrub, nil, fmt.Errorf("-bash-env-allow yalnız -bash-env=allowlist ile kullanılır (kip: %s)", mode)
	}
	return mode, extra, nil
}

// bashEnvStartupLine is the one startup log line: the mode, never a name or a value.
func bashEnvStartupLine(mode envfilter.Mode, _ []string) string {
	return "gateway: bash env mode: " + mode.String()
}
