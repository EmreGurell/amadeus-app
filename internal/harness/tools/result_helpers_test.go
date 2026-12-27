package tools

import (
	"strings"
	"testing"
)

func wantText(t *testing.T, r Result, wants ...string) {
	t.Helper()
	if r.IsError {
		t.Fatalf("failed: %s", r.Output)
	}
	for _, w := range wants {
		if !strings.Contains(r.Output, w) {
			t.Fatalf("missing %q in:\n%s", w, r.Output)
		}
	}
}

func wantFail(t *testing.T, r Result, class, text string) {
	t.Helper()
	if !r.IsError || !strings.HasPrefix(r.Output, class+":") || !strings.Contains(r.Output, text) {
		t.Fatalf("want %s … %q, got error=%v %s", class, text, r.IsError, r.Output)
	}
}
