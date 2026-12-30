package checkpoint

import (
	"testing"

	"amadeus/internal/winpath"
)

func TestARestoreMayWriteInAProjectOnAnyDrive(t *testing.T) {
	t.Setenv("HOME", `C:\Users\Ada`)
	t.Setenv("USERPROFILE", `C:\Users\Ada`)
	g := newGuard(t.TempDir(), []string{winpath.EveryDrive})
	if !g.allowed(`D:\Code\app\a.txt`) || g.allowed(`C:\Windows\a.txt`) || g.allowed(`C:\Users\Ada\.ssh\a`) {
		t.Fatal("the drives' ordinary folders, and only those")
	}
}
