package main

import (
	"strings"
	"testing"

	"amadeus/internal/envfilter"
)

func envFrom(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestResolveBashEnvDefaultsToScrub(t *testing.T) {
	mode, extra, err := resolveBashEnv("", "", envFrom(nil))
	if err != nil || mode != envfilter.Scrub || len(extra) != 0 {
		t.Fatalf("got %v %v %v, want scrub with no extras", mode, extra, err)
	}
}

func TestResolveBashEnvFlagBeatsEnvironment(t *testing.T) {
	mode, _, err := resolveBashEnv("inherit", "", envFrom(map[string]string{"AMADEUS_BASH_ENV": "allowlist"}))
	if err != nil || mode != envfilter.Inherit {
		t.Fatalf("flag must win: %v %v", mode, err)
	}
	mode, _, err = resolveBashEnv("", "", envFrom(map[string]string{"AMADEUS_BASH_ENV": "allowlist"}))
	if err != nil || mode != envfilter.Allowlist {
		t.Fatalf("environment fallback: %v %v", mode, err)
	}
}

func TestResolveBashEnvAllowNames(t *testing.T) {
	_, extra, err := resolveBashEnv("allowlist", " FOO, BAR ,FOO", envFrom(nil))
	if err != nil || strings.Join(extra, ",") != "FOO,BAR" {
		t.Fatalf("extra = %v, err = %v", extra, err)
	}
	_, extra, err = resolveBashEnv("allowlist", "", envFrom(map[string]string{"AMADEUS_BASH_ENV_ALLOW": "BAZ"}))
	if err != nil || strings.Join(extra, ",") != "BAZ" {
		t.Fatalf("env fallback extra = %v, err = %v", extra, err)
	}
}

func TestResolveBashEnvRejectsBadInput(t *testing.T) {
	for _, tc := range []struct{ mode, allow string }{
		{"bogus", ""},
		{"allowlist", "AMADEUS_GATEWAY_TOKEN"},
		{"allowlist", "AMADEUS_X_SECRET"},
		{"allowlist", "AMADEUS_APNS_KEY_PATH"},
		{"allowlist", "NPM_CONFIG_*"},
		{"scrub", "FOO"}, // names only mean something in allowlist mode
	} {
		if _, _, err := resolveBashEnv(tc.mode, tc.allow, envFrom(nil)); err == nil {
			t.Errorf("resolveBashEnv(%q, %q) accepted bad input", tc.mode, tc.allow)
		}
	}
}

func TestBashEnvStartupLineNamesOnlyTheMode(t *testing.T) {
	line := bashEnvStartupLine(envfilter.Allowlist, []string{"SECRET_LOOKING_NAME"})
	if line != "gateway: bash env mode: allowlist" {
		t.Fatalf("line = %q", line)
	}
}
