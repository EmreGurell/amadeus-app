package main

import (
	"strings"

	"amadeus/internal/claudesessions"
)

const (
	claudeImportEnv    = "AMADEUS_CLAUDE_IMPORT"
	claudeImportDirEnv = "AMADEUS_CLAUDE_IMPORT_DIR"
)

// claudeImportEnabled is the switch of continuing a Claude Code terminal chat
// in Amadeus (H8.5a): -claude-import or AMADEUS_CLAUDE_IMPORT=1. Off by
// default and fixed for the gateway's lifetime; off, the routes do not exist
// and the capability is not offered.
func claudeImportEnabled(flagValue bool, getenv func(string) string) bool {
	return flagValue || envTruthy(getenv(claudeImportEnv))
}

// claudeImportDirSetting is the folder the terminal's chats are read from:
// -claude-import-dir, else AMADEUS_CLAUDE_IMPORT_DIR, else ~/.claude/projects.
// Empty when none can be named.
func claudeImportDirSetting(flagValue string, getenv func(string) string, home string) string {
	for _, v := range []string{flagValue, getenv(claudeImportDirEnv)} {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return claudesessions.DefaultRoot(home)
}

// claudeImportLister is the sessions lister for the handler, nil when the
// switch is off or no folder can be named (one log line says so).
func claudeImportLister(on bool, dir string, logf func(string, ...any)) *claudesessions.Lister {
	if !on {
		return nil
	}
	if dir == "" {
		logf("gateway: -claude-import açık ama Claude Code klasörü bulunamadı (-claude-import-dir); sohbet sürdürme açılmadı")
		return nil
	}
	return claudesessions.New(dir)
}
