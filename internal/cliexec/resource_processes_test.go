//go:build unix

package cliexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/router"
	"amadeus/internal/systemresources"
)

func TestResourceProcessLifecycle(t *testing.T) {
	for _, mode := range []string{"blocking", "stream", "attachments"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			script := filepath.Join(dir, "fixture-cli")
			if os.WriteFile(script, []byte("#!/bin/sh\n"+thinkingCapabilityFixture+"exec sleep 20\n"), 0700) != nil {
				t.Fatal("fixture setup failed")
			}
			e := New(dir)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			stopped := false
			ctx = systemresources.WithOwner(ctx, systemresources.Owner{SessionID: "session-fixture", TurnID: "turn-fixture"}, func() bool { stopped = true; cancel(); return true })
			// This deliberately has the shape of an email; never include the value or
			// executor errors in test diagnostics.
			account := accounts.Account{ID: stringsJoinFixture(), Brand: "fixture", Command: script}
			done := make(chan error, 1)
			go func() {
				var err error
				switch mode {
				case "blocking":
					_, err = e.Run(ctx, account, "", nil, "", nil)
				case "stream":
					_, err = e.RunStream(ctx, account, "", nil, "", "", nil, func(router.StreamEvent) {})
				case "attachments":
					account.Brand = "claude"
					_, err = e.RunStreamWithAttachments(ctx, account, "", nil, "", "", nil, []router.StreamAttachment{{Kind: "text", Name: "fixture"}}, nil, func(router.StreamEvent) {})
				}
				done <- err
			}()
			deadline := time.NewTimer(time.Second)
			defer deadline.Stop()
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
			for len(e.Processes.List()) == 0 {
				select {
				case <-deadline.C:
					t.Fatal("process was not registered")
				case <-ticker.C:
				}
			}
			p := e.Processes.List()[0]
			if p.SessionID != "session-fixture" || p.TurnID != "turn-fixture" {
				t.Fatal("owner was not propagated")
			}
			if !e.Processes.Stop(p.PID) || !stopped {
				t.Fatal("turn cancellation was not used")
			}
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatal("execution did not cancel")
				}
			case <-ctx.Done():
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Fatal("process did not exit")
				}
			}
			if len(e.Processes.List()) != 0 || e.Processes.Stop(p.PID) {
				t.Fatal("process authority leaked")
			}
		})
	}
}
func stringsJoinFixture() string { return "fixture" + string(rune(64)) + "example.invalid" }

func TestResourceFailedStartIsNotRegistered(t *testing.T) {
	e := New(t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := e.Run(ctx, accounts.Account{Command: filepath.Join(t.TempDir(), "missing")}, "", nil, "", nil)
	if err == nil || len(e.Processes.List()) != 0 {
		t.Fatal("failed start retained authority")
	}
}
