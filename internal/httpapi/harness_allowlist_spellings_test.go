package httpapi

import (
	"reflect"
	"testing"
)

// Revoking a standing grant must also forget the session copies, which are
// stored under the current tool name even when the file entry is legacy.
func TestGrantSpellingsCoverLegacyAndCurrentNames(t *testing.T) {
	cases := map[string][]string{
		"write_file:docs/*": {"write_file:docs/*", "Write:docs/*"},
		"Write:docs/*":      {"Write:docs/*", "write_file:docs/*"},
		"bash:go test":      {"bash:go test", "Bash:go test"},
		"fsroot:/tmp":       {"fsroot:/tmp"},
		"no-colon":          {"no-colon"},
	}
	for in, want := range cases {
		if got := grantSpellings(in); !reflect.DeepEqual(got, want) {
			t.Errorf("grantSpellings(%q) = %v, want %v", in, got, want)
		}
	}
}
