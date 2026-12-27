package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestBrowserSwitchAndDirectory(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if browserEnabled(false, env(nil)) || !browserEnabled(true, env(nil)) || !browserEnabled(false, env(map[string]string{browserEnv: "1"})) || browserEnabled(false, env(map[string]string{browserEnv: "0"})) {
		t.Fatal("switch")
	}
	for _, c := range []struct{ flag, env, want string }{
		{"", "", filepath.Join("/h", ".amadeus", "browser")}, {"", "/opt/b", "/opt/b"}, {"/flag/b", "/opt/b", "/flag/b"},
	} {
		if got := browserDirSetting(c.flag, env(map[string]string{browserDirEnv: c.env}), "/h"); got != c.want {
			t.Fatalf("%+v: %s", c, got)
		}
	}
	if browserDirSetting("", env(nil), "") != "" {
		t.Fatal("no home")
	}
	dir := t.TempDir()
	if line := browserManifestWarning(dir); !strings.Contains(line, "install-browser.sh") || strings.Contains(line, dir) {
		t.Fatal(line)
	}
}
