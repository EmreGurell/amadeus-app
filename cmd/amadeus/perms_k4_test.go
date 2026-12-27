package main

// K4 acceptance 15: perms check reports reading an environment file in the
// root as a once-only card of the read_ask class, for Bash and for Read.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPermsCheckReportsEnvReads(t *testing.T) {
	dir := permsStateDir(t)
	work := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	if err := os.WriteFile(filepath.Join(work, ".env"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	type use struct{ ID, Class, Access string }
	check := func(args ...string) (permsCheckJSON, []use) {
		t.Helper()
		out, errOut, err := runPermsCmd(t, append([]string{"check", "-state-dir", dir, "-workdir", work, "-mode", "full_auto"}, args...)...)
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
		if strings.Contains(out, work) {
			t.Fatalf("output names the work directory: %s", out)
		}
		return got, prot.Protected
	}
	env := []use{{"project-env", "read_ask", "read"}}
	for _, args := range [][]string{
		{"--", "cat .env"},
		{"--", "grep KEY < .env"},
		{"-tool", "Read", "--", `{"path": ".env"}`},
	} {
		got, prot := check(args...)
		if got.Decision != "ask" || !got.OnceOnly || got.ModeAllows || !reflect.DeepEqual(prot, env) {
			t.Fatalf("%q: %+v %+v", args, got, prot)
		}
	}
	for _, args := range [][]string{
		{"--", "cat .env.example"},
		{"--", "echo x > .env"},
		{"-tool", "Read", "--", `{"path": ".env.example"}`},
	} {
		if got, prot := check(args...); got.Decision != "default" || len(prot) != 0 {
			t.Fatalf("%q: %+v %+v", args, got, prot)
		}
	}
}
