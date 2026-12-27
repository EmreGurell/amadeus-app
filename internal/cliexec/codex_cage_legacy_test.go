package cliexec

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/bridgeauth"
)

// With the cage on and a Codex that does not know the headers helper, no
// entry point may start Codex: the older route would put the bridge token in
// the environment of a process a caged command can inspect.
func TestCodexTurnDoesNotStartWhenTheLegacyRouteIsDeniedByTheCage(t *testing.T) {
	forget := bridgeauth.Register("127.0.0.1:5252", "tok-cage-test")
	defer forget()
	bridgeauth.SetLegacyAllowed(func() bool { return false })
	t.Cleanup(func() { bridgeauth.SetLegacyAllowed(nil) })

	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	cli := filepath.Join(dir, "codex")
	// Every call is logged with its environment's token variable; the probe
	// (`mcp get`) exits 1 like a CLI that does not know the key.
	script := "#!/bin/sh\necho \"$* TOKEN=$" + bridgeauth.EnvName + "\" >> " + calls + "\nexit 1\n"
	if err := os.WriteFile(cli, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	acc := shAccount(t, filepath.Join(dir, "cfg"))
	acc.Command = cli
	args := []string{
		"-c", `mcp_servers.amadeus.url="http://127.0.0.1:5252"`,
		"-c", `mcp_servers.amadeus.` + bridgeauth.HelperKey + `="/x mcp-headers /y"`,
	}
	e := &Executor{Timeout: time.Minute, ConfigBaseDir: derivedBase(t, "sh-test")}

	check := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, bridgeauth.ErrLegacyDenied) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	_, err := e.Run(context.Background(), acc, "hi", args, "", nil)
	check("Run", err)
	_, err = e.RunStream(context.Background(), acc, "hi", args, "", "", nil, nil)
	check("RunStream", err)
	_, err = e.runCodexAppServer(context.Background(), func() {}, acc, nil, args, "", func(*codexRPCConn, io.Reader) {})
	check("app-server", err)

	b, _ := os.ReadFile(calls)
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		if !strings.Contains(line, "mcp get amadeus") {
			t.Errorf("Codex was started for a turn: %q", line)
		}
		if strings.Contains(line, "tok-cage-test") {
			t.Errorf("token reached a process: %q", line)
		}
	}
}
