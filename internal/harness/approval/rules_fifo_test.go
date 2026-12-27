//go:build unix

package approval

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// H5.1c review 1, finding 3: a rules.json that is a FIFO with no writer must
// not hang the gateway's load or `perms validate`.
func TestRulesFileFIFODoesNotBlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), RulesFileName)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skip("no FIFOs here:", err)
	}
	type result struct {
		warnings []string
		err      error
	}
	done := make(chan result, 1)
	go func() {
		rs := NewRuleSet(path, nil)
		_, err := ReadRuleFile(path)
		done <- result{rs.Warnings(), err}
	}()
	select {
	case r := <-done:
		if !strings.Contains(strings.Join(r.warnings, "\n"), "normal dosya değil") {
			t.Fatalf("FIFO load: warnings %q", r.warnings)
		}
		if r.err == nil || !strings.Contains(r.err.Error(), "normal dosya değil") {
			t.Fatalf("FIFO validate: %v", r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a FIFO rules file blocked")
	}
}
