//go:build darwin || linux

package main

import (
	"bytes"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/envfilter"
)

// Fake values only; nothing here is a real credential.
const (
	fakeGatewayToken = "fake-gateway-token-3f9a1c7e"
	fakeTasksToken   = "fake-tasks-token-91b2d4a8"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := netListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// TestGatewayHidesSecretsFromStartupEnvironment runs the real binary: same PID
// after the self-exec, the startup environment the kernel keeps holds neither
// secret, and the gateway still authenticates with them (they live in the
// process environment).
func TestGatewayHidesSecretsFromStartupEnvironment(t *testing.T) {
	hidesSecrets(t, nil)
}

// A marker planted next to the secrets (a launcher or another process wrote
// it) must not switch the re-exec off: the secrets still leave the startup
// environment.
func TestGatewayHidesSecretsDespiteAPlantedMarker(t *testing.T) {
	hidesSecrets(t, []string{"AMADEUS_SECRET_FD=9"})
}

// A transfer that arrives but cannot be read stops the process: a gateway
// without its token must not start looking healthy.
func TestGatewayStopsWhenTheSecretTransferCannotBeRead(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "gateway")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cmd := exec.Command(bin, "-addr", freeAddr(t), "-cli-auto-update=false", "-allowed-origins", "none", "-harness-dir", "")
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir, "AMADEUS_SECRET_FD=9"}
	var logs lockedBuffer
	cmd.Stderr, cmd.Stdout = &logs, &logs
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatalf("exit 0; want a non-zero exit\n%s", logs.String())
		}
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("gateway kept running after a failed secret transfer\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "süreç durduruluyor") {
		t.Errorf("no clear message:\n%s", logs.String())
	}
}

func hidesSecrets(t *testing.T, extraEnv []string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "gateway")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	work := filepath.Join(dir, "work")
	home := filepath.Join(dir, "home")
	for _, d := range []string{work, home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	addr := freeAddr(t)
	cmd := exec.Command(bin, "-addr", addr, "-cli-auto-update=false",
		"-allowed-workdir-roots", work, "-allowed-origins", "none", "-harness-dir", "")
	cmd.Dir = work
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + dir,
		envfilter.EnvGatewayToken + "=" + fakeGatewayToken,
		envfilter.EnvTasksToken + "=" + fakeTasksToken,
	}
	cmd.Env = append(cmd.Env, extraEnv...)
	var logs lockedBuffer
	cmd.Stderr, cmd.Stdout = &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })

	url := "http://" + addr + "/v1/accounts"
	status := func(token string) int {
		req, _ := http.NewRequest("GET", url, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return -1
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	deadline := time.Now().Add(20 * time.Second)
	for status(fakeGatewayToken) == -1 {
		if time.Now().After(deadline) {
			t.Fatalf("gateway did not start:\n%s", redactFake(logs.String()))
		}
		time.Sleep(100 * time.Millisecond)
	}

	if got := status(fakeGatewayToken); got != 200 {
		t.Errorf("right token: status %d, want 200\n%s", got, redactFake(logs.String()))
	}
	if got := status("wrong-token"); got != 401 {
		t.Errorf("wrong token: status %d, want 401", got)
	}
	startup, err := startupEnvironment(pid)
	if err != nil {
		t.Fatalf("read startup environment: %v", err)
	}
	if strings.Contains(startup, fakeGatewayToken) || strings.Contains(startup, fakeTasksToken) {
		t.Error("a secret value is readable from the startup environment of the original PID")
	}
	if !strings.Contains(startup, "HOME="+home) {
		t.Error("startup environment lacks HOME: the block was not read, the check proves nothing")
	}
	if strings.Contains(logs.String(), fakeGatewayToken) || strings.Contains(logs.String(), fakeTasksToken) {
		t.Error("the log shows a secret value")
	}
}

// lockedBuffer is read while the process still writes to it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func redactFake(s string) string {
	s = strings.ReplaceAll(s, fakeGatewayToken, "<fake>")
	return strings.ReplaceAll(s, fakeTasksToken, "<fake>")
}
