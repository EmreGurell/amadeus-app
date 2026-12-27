package main

import (
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLSPSwitchAndDirectory(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if lspEnabled(false, env(nil)) || !lspEnabled(true, env(nil)) || !lspEnabled(false, env(map[string]string{lspEnv: "1"})) || lspEnabled(false, env(map[string]string{lspEnv: "0"})) {
		t.Fatal("anahtar yanlış")
	}
	home := "/Users/x"
	for _, c := range []struct {
		flag string
		env  map[string]string
		want string
	}{
		{"", nil, filepath.Join(home, ".amadeus", "lsp")},
		{"", map[string]string{lspDirEnv: "/opt/lsp"}, "/opt/lsp"},
		{"/flag/lsp", map[string]string{lspDirEnv: "/opt/lsp"}, "/flag/lsp"},
		{"  ", map[string]string{lspDirEnv: " "}, filepath.Join(home, ".amadeus", "lsp")},
	} {
		if got := lspDirSetting(c.flag, env(c.env), home); got != c.want {
			t.Errorf("%q %v = %q, want %q", c.flag, c.env, got, c.want)
		}
	}
	if got := lspDirSetting("", env(nil), ""); got != "" {
		t.Errorf("no home, no setting = %q", got)
	}
}

// H8.4a: the language servers' programs run outside the Bash cage, so a Bash
// command may read the directory but never write it, whichever way it is named.
func TestLSPDirectoryIsWriteProtectedForBash(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.String("lsp-dir", "/opt/amadeus-lsp", "")
	fs.Bool("lsp", false, "")
	got := gatewayProtection(fs, nil, func(k string) string {
		if k == lspDirEnv {
			return "/srv/lsp-from-env"
		}
		return ""
	}, "", t.TempDir())
	for _, want := range []string{"/opt/amadeus-lsp", "/srv/lsp-from-env"} {
		if !slices.Contains(got.Write, want) {
			t.Errorf("%s is not write-protected: write=%q all=%q", want, got.Write, got.All)
		}
		if slices.Contains(got.All, want) {
			t.Errorf("%s must stay readable (the server's programs)", want)
		}
	}
}

// H8.4b: the note after an edit is its own switch, off by default, and does
// nothing without -lsp.
func TestLSPAfterEditSwitch(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if lspAfterEditEnabled(false, env(nil)) || !lspAfterEditEnabled(true, env(nil)) ||
		!lspAfterEditEnabled(false, env(map[string]string{lspAfterEditEnv: "1"})) || lspAfterEditEnabled(false, env(map[string]string{lspAfterEditEnv: "0"})) {
		t.Fatal("anahtar yanlış")
	}
	if lspAfterEditEnv != "AMADEUS_LSP_AFTER_EDIT" {
		t.Fatal(lspAfterEditEnv)
	}
	if lspAfterEditIgnoredLine(true, false) == "" || lspAfterEditIgnoredLine(true, true) != "" || lspAfterEditIgnoredLine(false, false) != "" || lspAfterEditIgnoredLine(false, true) != "" {
		t.Fatal("kapalıyken ya da -lsp ile uyarı yazılmamalı; yalnız bayrak açık, -lsp kapalıyken yazılmalı")
	}
	if strings.Contains(lspAfterEditIgnoredLine(true, false), "\n") {
		t.Fatal("tek satır olmalı")
	}
}

func TestLSPWarnsOnceWhenThereIsNoManifest(t *testing.T) {
	dir := t.TempDir()
	line := lspManifestWarning(dir)
	if !strings.Contains(line, "install-lsp.sh") || strings.Contains(line, "\n") || strings.Contains(line, dir) {
		t.Fatalf("uyarı: %q", line)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := lspManifestWarning(dir); got != "" {
		t.Fatalf("manifest varken uyarı: %q", got)
	}
}
