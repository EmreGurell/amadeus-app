//go:build darwin

package main

import (
	"os"
	"path/filepath"
	"testing"

	"amadeus/internal/harness/sandbox"
)

// A command in the cage cannot read or rewrite the file that holds the cage's
// own setting, so it cannot switch its own cage off (H5.2e). The real
// sandbox-exec, a temporary directory as both the write root and the harness
// directory (the file sits UNDER a folder the command may write in).
func TestSettingFileCannotBeReadOrWrittenFromTheCage(t *testing.T) {
	root := requireCage(t)
	file := filepath.Join(root, sandbox.SettingFileName)
	if err := sandbox.SaveSetting(file, sandbox.Auto); err != nil {
		t.Fatal(err)
	}
	prot := sandbox.Protection{All: []string{file}}
	run := func(cmd string) (bool, string) {
		argv, cleanup, err := sandbox.Wrap(sandbox.Policy{WriteRoots: []string{root}, ProtectWrite: prot.Write, ProtectAll: prot.All}, "/bin/sh", cmd)
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		return runIn(root, argv)
	}
	for _, cmd := range []string{
		`echo '{"mode":"off"}' > ` + sandbox.SettingFileName, // rewrite it
		`rm ` + sandbox.SettingFileName,                      // delete it
		`mv ` + sandbox.SettingFileName + ` gone.json`,       // move it away
		`cat ` + sandbox.SettingFileName,                     // read it
	} {
		if ok, out := run(cmd); ok {
			t.Errorf("%q was allowed: %s", cmd, out)
		}
	}
	got, _, err := sandbox.LoadSetting(file)
	if err != nil || got != sandbox.Auto {
		t.Fatalf("the setting changed: %q, %v", got, err)
	}
	if ok, out := run("echo fine > beside.txt"); !ok {
		t.Fatalf("the rest of the folder must stay writable: %s", out)
	}
	// Discriminating: without the protection the same rewrite works.
	argv, cleanup, _ := sandbox.Wrap(sandbox.Policy{WriteRoots: []string{root}}, "/bin/sh", `echo '{"mode":"off"}' > `+sandbox.SettingFileName)
	defer cleanup()
	if ok, out := runIn(root, argv); !ok {
		t.Fatalf("without the protection the rewrite must work (else the test proves nothing): %s", out)
	}
	_ = os.Remove(file)
}
