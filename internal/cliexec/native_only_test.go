package cliexec

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/router"
)

// An account of a brand without a CLI starts nothing, whatever executable its
// row names (H3.1b) - also for a caller that did not go through the router.
func TestNativeOnlyBrandStartsNothing(t *testing.T) {
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	script := filepath.Join(dir, "cli")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch "+ran+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	e := &Executor{}
	a := accounts.Account{ID: "lm", Brand: "lmstudio", Local: true, Command: script}
	_, runErr := e.Run(context.Background(), a, "selam", nil, dir, nil)
	_, streamErr := e.RunStream(context.Background(), a, "selam", nil, dir, "", nil, func(router.StreamEvent) {})
	for _, err := range []error{runErr, streamErr} {
		if err == nil || !strings.Contains(err.Error(), "yalnız native motorda çalışır") {
			t.Errorf("err = %v", err)
		}
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the CLI ran")
	}
}
