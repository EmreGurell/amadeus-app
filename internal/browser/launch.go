package browser

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"amadeus/internal/envfilter"
	"amadeus/internal/harness/sandbox"
)

// CageFunc builds the policy of the browser's cage: writes only in writeRoot,
// the network only through proxyPort. The tool layer owns it (it knows the
// gateway's protected paths).
type CageFunc func(writeRoot, managedDir string, proxyPort int) (sandbox.Policy, error)

// process is a running browser in a process group of its own.
type process struct {
	pid  int
	run  string // its own directory, gone with it
	r    *os.File
	w    *os.File
	done chan struct{}

	mu     sync.Mutex
	reaped bool
}

func (p *process) kill() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.reaped {
		killGroup(p.pid)
	}
}

// launch starts the browser. There is no way to run it without the cage.
//
// --no-sandbox turns off Chromium's own inner sandbox: macOS does not let a
// caged process build another cage (it crashes, measured on 159). The cage
// here is therefore the boundary, and closes what the inner one would have:
// the person's files and every address but the proxy. A container has no rights
// for the inner one either.
func launch(cage CageFunc, m Manifest, dir string, proxyPort int) (*process, error) {
	if cage == nil {
		return nil, errors.New("browser: no cage configured")
	}
	run, err := newRunDir(dir)
	if err != nil {
		return nil, fmt.Errorf("browser: run directory: %w", err)
	}
	fail := func(err error) (*process, error) {
		_ = os.RemoveAll(run)
		return nil, err
	}
	policy, err := cage(run, dir, proxyPort)
	if err != nil {
		return fail(err)
	}
	policy.DenyNetwork, policy.ProxyPort, policy.OwnRootsOnly = true, proxyPort, true
	full, cleanup, err := sandbox.WrapArgv(policy, append([]string{m.Chromium.Path}, chromiumArgs(run, proxyPort)...)...)
	if err != nil {
		return fail(fmt.Errorf("browser: cage: %w", err))
	}
	fail2 := func(err error) (*process, error) {
		cleanup()
		return fail(err)
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return fail2(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_, _ = inR.Close(), inW.Close()
		return fail2(err)
	}
	cmd := envfilter.Command(full[0], full[1:]...)
	// Built from nothing: no variable of the gateway reaches the browser.
	// Chromium on macOS looks for its temporary directory past TMPDIR; without
	// the name of its own for it every download fails on a file outside the cage.
	cmd.Env = []string{"HOME=" + run, "TMPDIR=" + run, "MAC_CHROMIUM_TMPDIR=" + run, "PATH=/usr/bin:/bin", "LANG=en_US.UTF-8"}
	cmd.Dir = run
	cmd.ExtraFiles = []*os.File{inR, outW} // 3 and 4: --remote-debugging-pipe
	own(cmd)
	err = cmd.Start()
	_, _ = inR.Close(), outW.Close()
	if err != nil {
		_, _ = inW.Close(), outR.Close()
		return fail2(fmt.Errorf("browser: start: %w", err))
	}
	p := &process{pid: cmd.Process.Pid, run: run, r: outR, w: inW, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		p.mu.Lock()
		p.reaped = true
		killGroup(p.pid) // children that outlived it
		p.mu.Unlock()
		_, _ = p.r.Close(), p.w.Close()
		cleanup()
		_ = os.RemoveAll(run)
		close(p.done)
	}()
	return p, nil
}

func chromiumArgs(run string, proxyPort int) []string {
	args := []string{
		"--remote-debugging-pipe",
		"--user-data-dir=" + filepath.Join(run, "profile"),
		"--proxy-server=http://127.0.0.1:" + strconv.Itoa(proxyPort),
		"--proxy-bypass-list=<-loopback>", // this machine goes to the proxy too, which refuses it
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--no-sandbox", "--headless", "--hide-scrollbars", "--mute-audio", "--disable-gpu",
		"--use-mock-keychain", "--password-store=basic",
		"--no-first-run", "--no-default-browser-check", "--no-pings", "--deny-permission-prompts",
		"--disable-background-networking", "--disable-component-update", "--disable-default-apps",
		"--disable-domain-reliability", "--disable-sync", "--disable-breakpad", "--disable-crash-reporter", "--disable-extensions",
		"--metrics-recording-only", "--window-size=" + strconv.Itoa(viewWidth) + "," + strconv.Itoa(viewHeight),
	}
	if runtime.GOOS == "linux" {
		// /dev/shm is outside its cage; its own directory holds the shared memory.
		args = append(args, "--disable-dev-shm-usage")
	}
	return append(args, "about:blank")
}

const runPrefix = "run-"

// newRunDir makes the browser's own directory (<dir>/cache/run-<pid>-<random>),
// after removing the ones a dead gateway left behind. Nothing in it outlives
// the browser.
func newRunDir(dir string) (string, error) {
	root := filepath.Join(dir, "cache")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	kids, _ := os.ReadDir(root)
	for _, k := range kids {
		rest, ok := strings.CutPrefix(k.Name(), runPrefix)
		pid, _, ok2 := strings.Cut(rest, "-")
		n, err := strconv.Atoi(pid)
		if ok && ok2 && err == nil && n > 0 && k.IsDir() && !pidAlive(n) {
			_ = os.RemoveAll(filepath.Join(root, k.Name()))
		}
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	run := filepath.Join(root, runPrefix+strconv.Itoa(os.Getpid())+"-"+hex.EncodeToString(b[:]))
	if err := os.Mkdir(run, 0o700); err != nil {
		return run, err
	}
	return run, os.Mkdir(filepath.Join(run, UploadsDir), 0o700)
}
