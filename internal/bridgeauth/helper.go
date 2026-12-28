package bridgeauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"amadeus/internal/envfilter"
	"amadeus/internal/gwtemp"
)

// HelperKey is the mcp_servers.<name> key that makes Codex run a command and
// use the JSON object it prints as extra request headers. Measured live
// (codex 0.177.4): the value is one string split on whitespace (no quoting),
// the command runs once per Codex process, with no arguments of its own, in
// the turn's working directory, and its stdout must be a JSON object; a
// `Name: value` line is not accepted.
const HelperKey = "http_headers_helper"

// HeadersCommand is the gateway sub-command Codex runs as that helper.
const HeadersCommand = "mcp-headers"

const serverPrefix = "mcp_servers.amadeus."

// probeTimeout is a variable so a test can shorten it.
var probeTimeout = 20 * time.Second

// ErrLegacyDenied is what a turn is refused with when the headers helper
// cannot be used and the cage is on, where the older route (the token in
// Codex's environment) would hand the token to the caged command. The text is
// shown to the person; the reason goes to the log, without the token.
var ErrLegacyDenied = errors.New("Güvenlik kafesi açıkken bu Codex sürümü güvenli biçimde bağlanamıyor. Codex'i güncelle ya da Ayarlar → Güvenlik'ten kafesi kapat.")

var (
	legacyMu      sync.RWMutex
	legacyAllowed = func() bool { return true }
)

// SetLegacyAllowed installs the check for the older variable route (nil
// restores the default, which allows it). The gateway answers "is the cage
// off right now", read afresh on each call because the setting can change
// while it runs. With the cage off a command can read everything anyway, so
// the old route costs nothing; with it on, the route is forbidden. A hook, not
// an import, so this package does not depend on the sandbox.
func SetLegacyAllowed(f func() bool) {
	legacyMu.Lock()
	defer legacyMu.Unlock()
	if f == nil {
		f = func() bool { return true }
	}
	legacyAllowed = f
}

func legacyOK() bool {
	legacyMu.RLock()
	f := legacyAllowed
	legacyMu.RUnlock()
	return f()
}

// denyLegacy logs why the helper route failed and returns ErrLegacyDenied when
// the older route is not allowed now, else nil (the caller falls back).
func denyLegacy(reason string) error {
	if legacyOK() {
		return nil
	}
	log.Printf("köprü: güvenlik kafesi açık, ortam değişkeni yolu yasak; tur başlamıyor (%s)", reason)
	return ErrLegacyDenied
}

var (
	// codexAuthLegacyArg is the older route: the token in the Codex process's
	// environment, named by this key.
	codexAuthLegacyArg = serverPrefix + CodexConfigKey + "=" + strconv.Quote(EnvName)
)

// argIndex returns the index of the "-c" value that sets mcp_servers.amadeus.<key>.
func argIndex(args []string, key string) int {
	prefix := serverPrefix + key + "="
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-c" && strings.HasPrefix(args[i+1], prefix) {
			return i + 1
		}
	}
	return -1
}

// WriteHeadersFile stores token in a 0600 file inside gwtemp's private
// directory (the one the Bash sandbox closes) for RunHeaders to read.
func WriteHeadersFile(token string) (string, func(), error) {
	dir, err := gwtemp.Dir()
	if err != nil {
		return "", func() {}, err
	}
	f, err := os.CreateTemp(dir, "mcp-headers-*")
	if err != nil {
		return "", func() {}, err
	}
	path := f.Name()
	cleanup := func() { _ = os.Remove(path) }
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		cleanup()
		return "", func() {}, err
	}
	_, werr := f.WriteString(token)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		cleanup()
		return "", func() {}, werr
	}
	return path, cleanup, nil
}

// helperCommand builds the config string, or says it cannot: the value is split
// on whitespace with no quoting, so a path holding one would break the call.
func helperCommand(exe, file string) (string, bool) {
	for _, p := range []string{exe, file} {
		if p == "" || strings.ContainsAny(p, " \t\r\n\"'\\") {
			return "", false
		}
	}
	return exe + " " + HeadersCommand + " " + file, true
}

// helperBinaryUsable checks, before the turn starts, that exe names an
// executable regular file. The installer swaps the gateway binary with `mv`, so
// the path stays valid and the new binary knows the short mcp-headers form; no
// old binary is left on disk for Codex to find.
func helperBinaryUsable(exe string) bool {
	info, err := os.Stat(exe)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

// CodexAuthArgs returns the "-c" pair that gives Codex the bearer token of the
// registered bridge at bridgeURL, and the function that deletes what it made.
// The token is never on argv or in Codex's environment: Codex runs
// "<exe> mcp-headers <file>" and reads the header from its output. Where that
// cannot be set up (a path with whitespace, a binary that is missing or not
// executable, exe unknown) it names the environment variable instead, which
// PrepareCodex then fills, but only while the cage is off: with it on the
// result is ErrLegacyDenied. With no token registered there is nothing to
// leak, so that case keeps the older arguments either way.
func CodexAuthArgs(bridgeURL, exe string) ([]string, func(), error) {
	legacy := []string{"-c", codexAuthLegacyArg}
	u, err := url.Parse(bridgeURL)
	if err != nil {
		return legacy, func() {}, nil
	}
	token, ok := Lookup(u.Host)
	if !ok {
		return legacy, func() {}, nil
	}
	reason := ""
	if _, usable := helperCommand(exe, "/x"); !usable {
		reason = "yardımcı yolu boş ya da boşluk/tırnak içeriyor"
	} else if !helperBinaryUsable(exe) {
		reason = "yardımcı ikili yok ya da çalıştırılabilir değil"
	}
	if reason != "" {
		if err := denyLegacy(reason); err != nil {
			return nil, func() {}, err
		}
		return legacy, func() {}, nil
	}
	file, cleanup, err := WriteHeadersFile(token)
	if err != nil {
		if derr := denyLegacy("token dosyası yazılamadı"); derr != nil {
			return nil, func() {}, derr
		}
		return nil, func() {}, fmt.Errorf("bridgeauth: token file: %w", err)
	}
	command, ok := helperCommand(exe, file)
	if !ok {
		cleanup()
		if err := denyLegacy("token dosyası yolu boşluk/tırnak içeriyor"); err != nil {
			return nil, func() {}, err
		}
		return legacy, func() {}, nil
	}
	return []string{"-c", serverPrefix + HelperKey + "=" + strconv.Quote(command)}, cleanup, nil
}

// RunHeaders is the helper itself (args = the token file). It prints the
// header object and nothing else; errors never carry the token.
func RunHeaders(args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: mcp-headers <token-file>")
	}
	info, err := os.Lstat(args[0])
	if err != nil {
		return errors.New("token file unreadable")
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0) {
		return errors.New("token file must be a regular file readable by its owner only")
	}
	data, err := os.ReadFile(filepath.Clean(args[0]))
	if err != nil {
		return errors.New("token file unreadable")
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return errors.New("token file is empty")
	}
	return json.NewEncoder(out).Encode(map[string]string{"Authorization": "Bearer " + token})
}

var (
	probeMu    sync.Mutex
	probeCache = map[string]bool{} // CLI path + size + mtime -> accepts HelperKey
)

// resolveCLI returns the file a start of cliPath would run. A bare name is
// looked up on the PATH of env (the one the CLI is started with), else on the
// gateway's own; "" when it is not found.
func resolveCLI(cliPath string, env []string) string {
	if strings.ContainsRune(cliPath, filepath.Separator) {
		return cliPath
	}
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "PATH="); ok {
			for _, dir := range filepath.SplitList(v) {
				if dir == "" {
					continue // "" means the current directory; never search it
				}
				p := filepath.Join(dir, cliPath)
				if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
					return p
				}
			}
			return ""
		}
	}
	p, err := exec.LookPath(cliPath)
	if err != nil {
		return ""
	}
	return p
}

// cliKey identifies a CLI build: its path plus size and mtime, which change on
// every update (cheaper than starting it for --version).
func cliKey(cliPath string) string {
	info, err := os.Stat(cliPath)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%s|%d|%d", cliPath, info.Size(), info.ModTime().UnixNano())
}

// helperSupported asks the installed CLI whether it knows HelperKey: `mcp get`
// rejects an unknown -c key with a non-zero exit. A definite answer is cached
// per CLI build; a probe that could not run at all is not.
func helperSupported(cliPath string, env, args []string, helperAt int) bool {
	resolved := resolveCLI(cliPath, env)
	if resolved == "" {
		log.Printf("köprü: Codex yolu çözülemedi; yoklama çalışmadı, bu tur ortam değişkeni yoluna bağlı")
		return false
	}
	cliPath = resolved
	key := cliKey(cliPath)
	if key != "" {
		probeMu.Lock()
		v, ok := probeCache[key]
		probeMu.Unlock()
		if ok {
			return v
		}
	}
	probe := []string{"-c", "mcp_servers.amadeus.url=" + strconv.Quote("http://127.0.0.1:1"), "-c", args[helperAt], "mcp", "get", "amadeus"}
	if i := argIndex(args, "url"); i >= 0 {
		probe[1] = args[i]
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	cmd := envfilter.CommandContext(ctx, cliPath, probe...)
	if env != nil { // else keep the scrubbed helper environment
		cmd.Env = env
	}
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err != nil && ctx.Err() != nil:
		// The kill that ends a timed-out probe also shows up as an ExitError;
		// it says nothing about the CLI, so it is not remembered.
		log.Printf("köprü: Codex yoklaması zaman aşımına uğradı; bu tur ortam değişkeni yoluna bağlı")
		return false
	case err == nil:
		if key != "" {
			probeMu.Lock()
			probeCache[key] = true
			probeMu.Unlock()
		}
		return true
	case errors.As(err, &exitErr):
		if key != "" {
			probeMu.Lock()
			probeCache[key] = false
			probeMu.Unlock()
		}
		log.Printf("köprü: kurulu Codex %s anahtarını tanımıyor; ortam değişkeni yolu kullanılacak", HelperKey)
		return false
	default:
		log.Printf("köprü: Codex yoklaması çalışmadı (%v); bu tur ortam değişkeni yolu kullanılacak", err)
		return false
	}
}

// PrepareCodex returns the environment and arguments to start the Codex CLI at
// cliPath with. When args carry the headers helper and the CLI accepts it,
// nothing is added; when it does not (or the probe could not tell), the helper
// is swapped for the older variable route so the bridge keeps working, but
// only while the cage is off. With it on, the turn gets ErrLegacyDenied and
// nothing to start Codex with.
func PrepareCodex(cliPath string, env, args []string) ([]string, []string, error) {
	if at := argIndex(args, HelperKey); at >= 0 {
		if !helperSupported(cliPath, env, args, at) {
			if err := denyLegacy("CLI " + HelperKey + " anahtarını tanımıyor ya da yoklama bitmedi"); err != nil {
				return AppendEnv(env, nil), nil, err
			}
			args = append([]string(nil), args...)
			args[at] = codexAuthLegacyArg
		}
	}
	return AppendEnv(env, args), args, nil
}
