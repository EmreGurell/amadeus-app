package main

import (
	"flag"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestClaudeImportSwitch(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if claudeImportEnabled(false, env(nil)) || !claudeImportEnabled(true, env(nil)) ||
		!claudeImportEnabled(false, env(map[string]string{claudeImportEnv: "1"})) || claudeImportEnabled(false, env(map[string]string{claudeImportEnv: "0"})) {
		t.Fatal("anahtar yanlış")
	}
	if claudeImportEnv != "AMADEUS_CLAUDE_IMPORT" || claudeImportDirEnv != "AMADEUS_CLAUDE_IMPORT_DIR" {
		t.Fatal(claudeImportEnv, claudeImportDirEnv)
	}
}

func TestClaudeImportDirSetting(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	home := t.TempDir()
	cases := []struct {
		flag string
		env  map[string]string
		want string
	}{
		{"", nil, filepath.Join(home, ".claude", "projects")},
		{"/x/flag", map[string]string{claudeImportDirEnv: "/x/env"}, "/x/flag"},
		{"", map[string]string{claudeImportDirEnv: "/x/env"}, "/x/env"},
		{"  ", map[string]string{claudeImportDirEnv: " "}, filepath.Join(home, ".claude", "projects")},
	}
	for _, c := range cases {
		if got := claudeImportDirSetting(c.flag, env(c.env), home); got != c.want {
			t.Errorf("%q %v = %q, want %q", c.flag, c.env, got, c.want)
		}
	}
	if got := claudeImportDirSetting("", env(nil), ""); got != "" {
		t.Errorf("no home, no setting = %q", got)
	}
}

func TestClaudeImportListerIsNilWhenOffOrWithoutFolder(t *testing.T) {
	var lines []string
	logf := func(format string, _ ...any) { lines = append(lines, format) }
	if claudeImportLister(false, "/x", logf) != nil || len(lines) != 0 {
		t.Fatal("off must be silent and nil")
	}
	if claudeImportLister(true, "", logf) != nil || len(lines) != 1 || strings.Contains(lines[0], "\n") {
		t.Fatalf("on without a folder: %v", lines)
	}
	if claudeImportLister(true, t.TempDir(), logf) == nil {
		t.Fatal("on with a folder")
	}
}

// H8.5a: the terminal's chats are read by the gateway at run time, so a Bash
// command may read the folder but must never write it (a planted session file
// would be offered for import), however it is named.
func TestClaudeImportDirectoryIsWriteProtectedForBash(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.String("claude-import-dir", "/home/x/claude-projects", "")
	fs.Bool("claude-import", false, "")
	got := gatewayProtection(fs, nil, func(k string) string {
		if k == claudeImportDirEnv {
			return "/srv/claude-from-env"
		}
		return ""
	}, "", t.TempDir())
	for _, want := range []string{"/home/x/claude-projects", "/srv/claude-from-env"} {
		if !slices.Contains(got.Write, want) {
			t.Errorf("%s is not write-protected: write=%q all=%q", want, got.Write, got.All)
		}
		if slices.Contains(got.All, want) {
			t.Errorf("%s must stay readable", want)
		}
	}
}
