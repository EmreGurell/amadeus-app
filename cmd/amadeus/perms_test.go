package main

// H5.1c acceptance 9: `amadeus perms check` and `amadeus perms validate`,
// against a temporary state directory. No command is ever run.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func runPermsCmd(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut strings.Builder
	err := run(context.Background(), append([]string{"perms"}, args...), strings.NewReader(""), &out, &errOut)
	return out.String(), errOut.String(), err
}

const permsRules = `{"version": 1, "rules": [
	{"id": "no-publish", "tool": "Bash", "prefix": ["npm", "publish"], "decision": "deny",
	 "reason": "paket yayını elle yapılır", "match": ["npm publish"], "not_match": ["npm install"]},
	{"id": "ask-push", "tool": "Bash", "prefix": ["git", "push"], "decision": "ask",
	 "reason": "push öncesi bak", "match": ["git push origin main"]},
	{"id": "go-test", "tool": "Bash", "prefix": ["go", "test"], "decision": "allow", "match": ["go test ./..."]},
	{"id": "broken", "tool": "Bash", "prefix": ["git", "log"], "decision": "ask", "reason": "x", "match": ["git logout"]}
]}`

// permsStateDir is a state directory holding rules and an allowlist that
// would cover go build, which perms check must not read.
func permsStateDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "harness")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rules.json"), []byte(permsRules), 0o600); err != nil {
		t.Fatal(err)
	}
	allow := `[{"agent_id": "", "signature": "Bash:go build", "granted_at": "2026-01-01T00:00:00Z"}]`
	if err := os.WriteFile(filepath.Join(dir, "allowlist.json"), []byte(allow), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

type permsCheckJSON struct {
	Decision      string   `json:"decision"`
	Reason        string   `json:"reason"`
	OnceOnly      bool     `json:"once_only"`
	ModeAllows    bool     `json:"mode_allows"`
	Signatures    []string `json:"signatures"`
	Rules         []string `json:"rules"`
	Warnings      []string `json:"warnings"`
	Mode          string   `json:"mode"`
	AllowlistRead *bool    `json:"allowlist_read"`
}

func permsCheck(t *testing.T, args ...string) permsCheckJSON {
	t.Helper()
	out, errOut, err := runPermsCmd(t, append([]string{"check"}, args...)...)
	if err != nil {
		t.Fatalf("perms check %q: %v (%s)", args, err, errOut)
	}
	var got permsCheckJSON
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("perms check output is not JSON: %v\n%s", err, out)
	}
	if got.AllowlistRead == nil || *got.AllowlistRead {
		t.Fatalf("output does not say the allowlist was left unread: %s", out)
	}
	if got.Rules == nil || got.Warnings == nil || got.Signatures == nil {
		t.Fatalf("lists must be arrays, not null: %s", out)
	}
	return got
}

func TestPermsCheck(t *testing.T) {
	dir := permsStateDir(t)
	work := t.TempDir()
	base := []string{"-state-dir", dir, "-workdir", work}

	got := permsCheck(t, append(base, "-mode", "full_auto", "--", "nice", "npm", "publish")...)
	if got.Decision != "deny" || !reflect.DeepEqual(got.Rules, []string{"no-publish"}) || got.Reason != "paket yayını elle yapılır" {
		t.Fatalf("deny: %+v", got)
	}
	if !strings.Contains(strings.Join(got.Warnings, "\n"), "broken") {
		t.Fatalf("warnings %q do not report the dropped rule", got.Warnings)
	}

	got = permsCheck(t, append(base, "-mode", "full_auto", "--", "git push origin main")...)
	if got.Decision != "ask" || !got.OnceOnly || got.ModeAllows {
		t.Fatalf("ask in full_auto: %+v", got)
	}

	got = permsCheck(t, append(base, "--", "go", "test", "./...")...)
	if got.Decision != "allow" || !reflect.DeepEqual(got.Signatures, []string{"Bash:go test"}) || got.Mode != "ask" {
		t.Fatalf("allow: %+v", got)
	}
	got = permsCheck(t, append(base, "--", "go test ./... && rm x")...)
	if got.Decision != "default" || !got.OnceOnly {
		t.Fatalf("allow through rm: %+v", got)
	}

	// The allowlist next to the rules holds Bash:go build; check ignores it.
	got = permsCheck(t, append(base, "--", "go", "build")...)
	if got.Decision != "default" || got.ModeAllows || len(got.Rules) != 0 {
		t.Fatalf("go build: %+v, want the default flow without the standing grant", got)
	}
	got = permsCheck(t, append(base, "-mode", "full_auto", "--", "go", "build")...)
	if got.Decision != "default" || !got.ModeAllows {
		t.Fatalf("go build in full_auto: %+v", got)
	}
	got = permsCheck(t, append(base, "--", "rm", "-rf", "/")...)
	if got.Decision != "block" {
		t.Fatalf("blocklist: %+v", got)
	}
	got = permsCheck(t, append(base, "-tool", "Read", "--", `{"path": "a.txt"}`)...)
	if got.Decision != "default" || !got.ModeAllows {
		t.Fatalf("Read: %+v", got)
	}
	if _, _, err := runPermsCmd(t, append([]string{"check"}, append(base, "-tool", "Read", "--", "a.txt")...)...); err == nil {
		t.Fatal("a tool input that is not JSON was accepted")
	}

	if _, _, err := runPermsCmd(t, append([]string{"check"}, append(base, "-mode", "yolo", "--", "ls")...)...); err == nil {
		t.Fatal("an unknown mode was accepted")
	}
	if _, _, err := runPermsCmd(t, append([]string{"check"}, base...)...); err == nil {
		t.Fatal("check without a command succeeded")
	}
}

// H5.1e acceptance 8: perms check names the protected paths a command
// reaches, and the decision they make.
func TestPermsCheckProtectedPaths(t *testing.T) {
	dir := permsStateDir(t)
	work := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	base := []string{"-state-dir", dir, "-workdir", work, "-mode", "full_auto"}
	type use struct{ ID, Class, Access string }
	check := func(args ...string) (permsCheckJSON, []use) {
		t.Helper()
		out, errOut, err := runPermsCmd(t, append([]string{"check"}, append(base, args...)...)...)
		if err != nil {
			t.Fatalf("perms check %q: %v (%s)", args, err, errOut)
		}
		var got permsCheckJSON
		var prot struct {
			Protected []use `json:"protected"`
		}
		if json.Unmarshal([]byte(out), &got) != nil || json.Unmarshal([]byte(out), &prot) != nil {
			t.Fatalf("output is not JSON: %s", out)
		}
		if !strings.Contains(out, `"protected":`) || prot.Protected == nil {
			t.Fatalf("protected must be an array, not missing or null: %s", out)
		}
		return got, prot.Protected
	}
	got, prot := check("--", "cat ~/.ssh/id_rsa")
	if got.Decision != "deny" || !reflect.DeepEqual(prot, []use{{"ssh", "secret", "read"}}) {
		t.Fatalf("secret: %+v %+v", got, prot)
	}
	got, prot = check("--", "echo x > .git/config")
	if got.Decision != "ask" || !got.OnceOnly || !reflect.DeepEqual(prot, []use{{"git", "protected", "write"}}) {
		t.Fatalf("protected write: %+v %+v", got, prot)
	}
	got, prot = check("--", "echo '{}' > "+filepath.Join(dir, "allowlist.json"))
	if got.Decision != "deny" || !reflect.DeepEqual(prot, []use{{"amadeus-permissions", "protected", "write"}}) {
		t.Fatalf("permission file: %+v %+v", got, prot)
	}
	got, prot = check("-tool", "Write", "--", `{"path": ".claude/settings.json", "content": "{}"}`)
	if got.Decision != "ask" || !reflect.DeepEqual(prot, []use{{"agent-config", "protected", "write"}}) {
		t.Fatalf("Write: %+v %+v", got, prot)
	}
	got, prot = check("--", "ls")
	if got.Decision != "default" || len(prot) != 0 {
		t.Fatalf("ls: %+v %+v", got, prot)
	}
}

// The default state directory follows AMADEUS_HOME, as `amadeus chat` does.
func TestPermsCheckFindsRulesUnderAmadeusHome(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "harness")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rules.json"), []byte(permsRules), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AMADEUS_HOME", home)
	if got := permsCheck(t, "--", "npm", "publish"); got.Decision != "deny" {
		t.Fatalf("rules under AMADEUS_HOME not used: %+v", got)
	}
}

func TestPermsValidate(t *testing.T) {
	dir := permsStateDir(t)
	out, _, err := runPermsCmd(t, "validate", "-state-dir", dir)
	var silent errSilent
	if err == nil || !errors.As(err, &silent) {
		t.Fatalf("validate with an invalid rule: err=%v, want a silent failure (exit 1)", err)
	}
	for _, want := range []string{"broken", "git logout", "3"} {
		if !strings.Contains(out, want) {
			t.Errorf("validate output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, dir) {
		t.Fatal("validate prints the file path")
	}

	good := filepath.Join(t.TempDir(), "good.json")
	if err := os.WriteFile(good, []byte(`{"version": 1, "rules": [{"id": "w", "tool": "Write", "decision": "deny", "reason": "r"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, _, err := runPermsCmd(t, "validate", good); err != nil || !strings.Contains(out, "1") {
		t.Fatalf("valid file: err=%v out=%q", err, out)
	}

	broken := filepath.Join(t.TempDir(), "broken.json")
	if err := os.WriteFile(broken, []byte(`{"version": 1, "rules": [`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPermsCmd(t, "validate", broken); err == nil {
		t.Fatal("a file that is not JSON validated")
	}
	if _, _, err := runPermsCmd(t, "validate", filepath.Join(t.TempDir(), "yok.json")); err == nil {
		t.Fatal("a missing file validated")
	}
}
