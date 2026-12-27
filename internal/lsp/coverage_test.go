package lsp

import (
	"context"
	"path/filepath"
	"testing"

	"amadeus/internal/harness/sandbox"
)

func TestReferencesNameThePackagesTheServerDidNotLoad(t *testing.T) {
	e := newFakeEnv(t, "", nil)
	file := goProject(e, "p")
	root := filepath.Dir(file)
	ask := func() RefReport {
		t.Helper()
		rep, err := e.pool.ReferencesReport(context.Background(), e.in(file, 3, "func"))
		if err != nil || rep.Unchecked || len(rep.Locations) == 0 {
			t.Fatalf("%+v, %v", rep, err)
		}
		return rep
	}
	if rep := ask(); len(rep.Missing) != 0 {
		t.Fatalf("%v", rep.Missing)
	}
	// None of these is a package "./..." would load.
	e.file("p/onlytest/a_test.go", "package a\n")
	e.file("p/other/os.go", "//go:build plan9\n\npackage a\n")
	e.file("p/tagged/t.go", "//go:build sometag\n\npackage a\n")
	e.file("p/testdata/a.go", "package a\n")
	e.file("p/_x/a.go", "package a\n")
	e.file("p/nested/go.mod", "module n\n")
	e.file("p/nested/a.go", "package a\n")
	if rep := ask(); len(rep.Missing) != 0 {
		t.Fatalf("%v", rep.Missing)
	}
	e.file("p/internal/b/b.go", "package b\n")
	if rep := ask(); len(rep.Missing) != 1 || rep.Missing[0] != filepath.Join(root, "internal", "b") {
		t.Fatalf("%v", rep.Missing)
	}
	e.file("p/go.mod", "module x\n\nignore (\n\t./internal // generated\n)\n")
	if rep := ask(); len(rep.Missing) != 0 {
		t.Fatalf("ignored directory reported: %v", rep.Missing)
	}
}

func TestAProjectWithNothingLoadedIsMissingWhole(t *testing.T) {
	e := newFakeEnv(t, "nopkgs", nil)
	file := goProject(e, "p")
	rep, err := e.pool.ReferencesReport(context.Background(), e.in(file, 3, "func"))
	if err != nil || len(rep.Missing) != 1 || rep.Missing[0] != filepath.Dir(file) {
		t.Fatalf("%+v, %v", rep, err)
	}
}

func TestWorkspaceMembersAreChecked(t *testing.T) {
	e := newFakeEnv(t, "", nil)
	file := goProject(e, "p")
	ask := func() RefReport {
		t.Helper()
		rep, err := e.pool.ReferencesReport(context.Background(), e.in(file, 3, "func"))
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	e.file("p/m/go.mod", "module m\n")
	e.file("p/m/m.go", "package m\n")
	if rep := ask(); len(rep.Missing) != 0 || rep.Unchecked {
		t.Fatalf("a module nobody uses: %+v", rep)
	}
	e.file("p/go.work", "go 1.26\n\nuse (\n\t.\n\t./m\n)\n")
	if rep := ask(); len(rep.Missing) != 1 || filepath.Base(rep.Missing[0]) != "m" {
		t.Fatalf("a member that was not loaded: %+v", rep)
	}
	e.file("p/go.work", "go 1.26\n\nuse ../elsewhere\n")
	if rep := ask(); !rep.Unchecked {
		t.Fatalf("a member outside the root: %+v", rep)
	}
}

func TestClosedDirectoriesAreNotPartOfTheCheck(t *testing.T) {
	e := newFakeEnv(t, "", nil)
	file := goProject(e, "p")
	z := e.file("p/accounts/x/z.go", "package z\n")
	old := sandbox.CurrentProtection()
	sandbox.SetProtection(sandbox.Protection{All: []string{filepath.Dir(filepath.Dir(z))}})
	t.Cleanup(func() { sandbox.SetProtection(old) })
	rep, err := e.pool.ReferencesReport(context.Background(), e.in(file, 3, "func"))
	if err != nil || len(rep.Missing) != 0 || rep.Unchecked {
		t.Fatalf("%+v, %v", rep, err)
	}
}
