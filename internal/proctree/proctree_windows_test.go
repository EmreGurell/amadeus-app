//go:build windows

package proctree

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestOwnEndsTheDescendants(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// ping is the grandchild: it would run for a minute after its parent.
	cmd := exec.CommandContext(ctx, "cmd", "/c", "ping -n 61 127.0.0.3 >nul")
	Own(cmd, time.Second)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	cancel()
	_ = cmd.Wait()
	out, err := exec.Command("powershell", "-NoProfile", "-Command", "(Get-CimInstance Win32_Process -Filter \"Name='PING.EXE'\").CommandLine").Output()
	if err != nil || strings.Contains(string(out), "127.0.0.3") {
		t.Fatalf("still running: %q %v", out, err)
	}
}
