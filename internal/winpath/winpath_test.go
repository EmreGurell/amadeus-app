package winpath

import (
	"slices"
	"testing"
)

func TestOrdinaryFolders(t *testing.T) {
	const home = `C:\Users\Ada`
	for p, want := range map[string]bool{
		`C:\Projects\app`: true, `c:\Projeler`: true, `D:\Code`: true, `D:\Users\x`: true, `D:/Code`: true, `C:\Projects\.git`: true, `C:\Windows Kits`: true,
		`C:\`: false, `D:\`: false, `D:`: false, `C:\Windows\x`: false, `D:\windows`: false, `C:\Program Files (x86)\x`: false, `C:\ProgramData`: false, `C:\Boot\x`: false,
		`C:\Users`: false, `C:\Users\other\x`: false, `C:\Users\Ada`: false, `C:\Users\ada\.ssh`: false, `C:\Users\Ada\source`: false,
		`C:\.x`: false, `C:\$Recycle.Bin\x`: false, `\\srv\share\x`: false, `/etc`: false, ``: false, `Code`: false,
	} {
		if got := Ordinary(home, p); got != want {
			t.Errorf("%q: %v", p, got)
		}
	}
	// A home that was moved to another drive keeps its hidden folders.
	if Ordinary(`D:\Home\Ada`, `D:\Home\Ada\.ssh`) || Ordinary(`D:\Home\Ada`, `D:\Home`) || !Ordinary(`D:\Home\Ada`, `D:\Code`) || !Ordinary(`D:\Home\Ada`, `D:\Home\Adam`) {
		t.Error("home on another drive")
	}
}

func TestRootsNameOnlyTheFoldersOwnDrive(t *testing.T) {
	t.Setenv("HOME", `C:\Users\Ada`)
	t.Setenv("USERPROFILE", `C:\Users\Ada`)
	roots := []string{"/a", EveryDrive}
	if got := Roots(roots, `D:\Code`); !slices.Equal(got, []string{"/a", `D:\`}) {
		t.Fatal(got)
	}
	if got := Roots(roots, `C:\Windows`); !slices.Equal(got, []string{"/a"}) {
		t.Fatal(got)
	}
}
