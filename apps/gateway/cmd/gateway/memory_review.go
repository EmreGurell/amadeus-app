package main

import (
	"strings"
)

// memoryReviewEnv turns the memory review (H4.2a) off: AMADEUS_MEMORY_REVIEW=0.
const memoryReviewEnv = "AMADEUS_MEMORY_REVIEW"

// memoryReviewEnabled is on by default. -memory-review=false, or the
// environment variable set to 0, false, no or off, turns it off (the launchers
// cannot always take a flag).
func memoryReviewEnabled(flagValue bool, getenv func(string) string) bool {
	switch strings.ToLower(strings.TrimSpace(getenv(memoryReviewEnv))) {
	case "0", "false", "no", "off":
		return false
	}
	return flagValue
}

// memoryReviewHarnessDir is the harness directory the review keeps its files
// under, or "" (off) when the switch is off.
func memoryReviewHarnessDir(enabled bool, harnessDir string) string {
	if !enabled {
		return ""
	}
	return harnessDir
}
