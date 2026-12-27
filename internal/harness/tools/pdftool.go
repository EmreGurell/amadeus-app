package tools

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Poppler as an external program (H2.9a-3). Read parses a PDF with poppler's
// command-line tools instead of a Go PDF library: a library would be a new
// go.mod dependency and still could not render a scanned page, while poppler
// does both and is a package away on every platform the gateway runs on. It
// is optional: without it Read says how to install it and everything else
// keeps working.
//
// The commands run without a shell, arguments as a slice, "--" before the
// file (poppler's parseargs ends option parsing there; checked in
// utils/parseargs.cc of poppler 20.09 and 26.07), and the file is always the
// absolute path Workdir.Resolve produced, so a name like "-upw" or "; rm" is
// only ever a file name.

// pdfToolDirs is where poppler is looked for, and the only place: not the
// environment's PATH. A PATH entry the model can write to (a project's bin
// directory, ~/.local/bin) would let a planted "pdftotext" run with every
// PDF read, outside the approval a Bash command needs. These are the
// directories a package manager installs poppler into, searched in order;
// the gateway runs under launchd or systemd, whose PATH often lacks
// Homebrew's directories anyway. There is no gateway setting for more: none
// exists for program locations, and a PDF reader is not worth a new one.
// Windows has no standard install directory for poppler (it comes from
// conda, scoop or a zip), so there it is not found and Read says so.
var pdfToolDirs = defaultPDFToolDirs(runtime.GOOS)

func defaultPDFToolDirs(goos string) []string {
	switch goos {
	case "darwin":
		return []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin"}
	case "windows":
		return nil
	default:
		// Homebrew on Linux installs under its own prefix.
		return []string{"/usr/local/bin", "/usr/bin", "/bin", "/home/linuxbrew/.linuxbrew/bin"}
	}
}

// SetPDFToolDirsForTest makes dirs the only places poppler is looked for and
// clears the cache; restore undoes both. Tests of other packages use it to
// point Read at fake poppler scripts (tests only).
func SetPDFToolDirsForTest(dirs []string) (restore func()) {
	old := pdfToolDirs
	pdfToolDirs = dirs
	clearPDFToolCache()
	return func() {
		pdfToolDirs = old
		clearPDFToolCache()
	}
}

// pdfToolCache keeps a found tool's path for the life of the process. Only a
// hit is kept: once poppler is installed the next call finds it without a
// gateway restart.
var pdfToolCache struct {
	sync.Mutex
	paths map[string]string
}

func clearPDFToolCache() {
	pdfToolCache.Lock()
	pdfToolCache.paths = nil
	pdfToolCache.Unlock()
}

// errPDFToolMissing: a poppler program is in none of pdfToolDirs.
var errPDFToolMissing = errors.New("poppler programı bulunamadı")

// popplerInstallAdvice is the actionable half of every "poppler missing" text.
const popplerInstallAdvice = "PDF okumak için poppler gerekli: macOS'ta `brew install poppler`, Debian / Ubuntu'da `apt install poppler-utils`"

// findPDFTool returns the absolute path of poppler program name: the first
// pdfToolDirs entry holding it as a regular, executable file. Homebrew's bin
// entries are symlinks into its Cellar, so the link is followed (os.Stat);
// what it ends at must still be a regular executable file.
func findPDFTool(name string) (string, error) {
	pdfToolCache.Lock()
	defer pdfToolCache.Unlock()
	if p, ok := pdfToolCache.paths[name]; ok {
		return p, nil
	}
	file := name
	if runtime.GOOS == "windows" {
		file += ".exe"
	}
	p := ""
	for _, dir := range pdfToolDirs {
		if !filepath.IsAbs(dir) {
			continue
		}
		cand := filepath.Join(dir, file)
		// Windows has no execute bit; the .exe suffix is the test there.
		if fi, err := os.Stat(cand); err == nil && fi.Mode().IsRegular() && (runtime.GOOS == "windows" || fi.Mode()&0o111 != 0) {
			p = cand
			break
		}
	}
	if p == "" {
		return "", errPDFToolMissing
	}
	if pdfToolCache.paths == nil {
		pdfToolCache.paths = map[string]string{}
	}
	pdfToolCache.paths[name] = p
	return p, nil
}

// PDFReadAvailable reports whether Read can read a PDF here: the poppler
// programs it needs before anything runs (pdfinfo and pdftotext, readPDFFile)
// are found where findPDFTool looks, the same search and the same cache. Only
// a hit is cached, so poppler installed while the gateway runs is seen on the
// next call. pdftoppm is not required: without it a page with no text layer
// is listed as not read, the rest of the document is read (Read's own
// behavior). The gateway's native main chat takes a PDF attachment only when
// this is true (H3.6e).
func PDFReadAvailable() bool {
	for _, name := range []string{"pdfinfo", "pdftotext"} {
		if _, err := findPDFTool(name); err != nil {
			return false
		}
	}
	return true
}

// PopplerInstallAdvice is popplerInstallAdvice for callers outside the
// package that refuse a PDF for the same reason Read would.
const PopplerInstallAdvice = popplerInstallAdvice

// pdfMaxConcurrentReads bounds PDF reads process-wide, in the style of
// mediaMaxConcurrentDecodes. Read is parallel-safe and a native turn runs up
// to 8 calls at once, more across sessions; a PDF read holds a private copy
// of the file (up to pdfMaxFileBytes on disk) and runs poppler, whose parser
// memory -scale-to does not bound. Two keeps a turn reading two documents
// side by side as fast as before; a third call waits for a slot.
const pdfMaxConcurrentReads = 2

// pdfReadSlots holds one token per PDF read in progress.
var pdfReadSlots = make(chan struct{}, pdfMaxConcurrentReads)

// acquirePDFSlot waits for a PDF read slot; a canceled call returns at once
// instead of queueing behind other reads.
func acquirePDFSlot(ctx context.Context) (release func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case pdfReadSlots <- struct{}{}:
		return func() { <-pdfReadSlots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// forgetPDFTool drops a cached path that no longer starts (the tool was
// uninstalled or moved).
func forgetPDFTool(name string) {
	pdfToolCache.Lock()
	defer pdfToolCache.Unlock()
	delete(pdfToolCache.paths, name)
}

// Process bounds. Poppler is fast on ordinary files (pdftotext of one page,
// pdftoppm of one page at 1568 px: tens of milliseconds to a second) but a
// hostile or pathological PDF can make it spin or print without end. The
// time limits are variables only so tests can shorten them.
var (
	// pdfInfoTimeout bounds pdfinfo, which only reads the trailer and page
	// tree.
	pdfInfoTimeout = 15 * time.Second
	// pdfTextPageTimeout bounds pdftotext for one page.
	pdfTextPageTimeout = 15 * time.Second
	// pdfRenderPageTimeout bounds pdftoppm for one page; rasterising a page
	// full of vector art takes longer than extracting its text.
	pdfRenderPageTimeout = 30 * time.Second
	// pdfCallTimeout bounds all poppler work of one Read call: 20 text pages
	// and 5 rendered ones at their worst would be 7.5 minutes, longer than a
	// turn should wait on one tool call.
	pdfCallTimeout = 2 * time.Minute
)

const (
	// pdfTextMaxBytes caps what pdftotext may print for one page. 20 pages of
	// it are rendered into a readFileMaxChars (100 000) budget, so 2 MiB a
	// page is far past anything shown; past it the process is killed rather
	// than letting a crafted page fill memory.
	pdfTextMaxBytes = 2 << 20
	// pdfInfoMaxBytes caps pdfinfo's report (a few hundred bytes normally;
	// a long title or metadata string makes it larger).
	pdfInfoMaxBytes = 256 << 10
	// pdfStderrMaxBytes caps poppler's diagnostics: a damaged file can print
	// one warning per object.
	pdfStderrMaxBytes = 16 << 10
	// pdfWaitDelay is how long Wait waits for the pipes after the kill.
	pdfWaitDelay = 2 * time.Second
)

// pdfRunResult is one finished poppler run.
type pdfRunResult struct {
	stdout    []byte
	stderr    string
	overflow  bool // stdout passed its cap; the process was killed
	exitError bool // the program ran and exited non-zero
}

// errPDFTimeout: the run passed its own time limit (not the caller's ctx).
var errPDFTimeout = errors.New("poppler süre sınırını aştı")

// pdfTestRunHook, when set (tests only), is called with every started
// poppler process.
var pdfTestRunHook func(*exec.Cmd)

// runPDFTool runs poppler program name with args. The process gets its own
// process group, killed as a whole when ctx ends, when timeout passes or when
// stdout overflows maxStdout. Its environment is reduced to what poppler
// needs, with scratch (the call's private directory) as its home and temp
// directory (see pdfToolEnv). err is ctx's error, errPDFTimeout,
// errPDFToolMissing, or a start failure; a non-zero exit is not an error
// here (exitError) because poppler's stderr says what went wrong. A start
// failure names the program's path: callers show pdfFailure, not err.
func runPDFTool(ctx context.Context, name, scratch string, timeout time.Duration, maxStdout int, args ...string) (pdfRunResult, error) {
	bin, err := findPDFTool(name)
	if err != nil {
		return pdfRunResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return pdfRunResult{}, err
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.Command(bin, args...)
	cmd.Env = pdfToolEnv(bin, scratch)
	cmd.Stdin = nil
	configureCommandProcess(cmd)
	cmd.WaitDelay = pdfWaitDelay
	var killOnce sync.Once
	kill := func() { killOnce.Do(func() { _ = killProcessGroup(cmd) }) }
	stdout := &cappedBuffer{max: maxStdout, onOverflow: kill}
	stderr := &cappedBuffer{max: pdfStderrMaxBytes}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Start(); err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound) {
			forgetPDFTool(name)
			return pdfRunResult{}, errPDFToolMissing
		}
		return pdfRunResult{}, err
	}
	if pdfTestRunHook != nil {
		pdfTestRunHook(cmd)
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-runCtx.Done():
			kill()
		case <-done:
		}
	}()
	werr := cmd.Wait()
	close(done)

	res := pdfRunResult{stdout: stdout.bytes(), stderr: stderr.String(), overflow: stdout.overflowed()}
	if res.overflow {
		return res, nil
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if runCtx.Err() != nil {
		return res, errPDFTimeout
	}
	if werr != nil {
		var exit *exec.ExitError
		if !errors.As(werr, &exit) {
			return res, werr
		}
		res.exitError = true
	}
	return res, nil
}

// pdfToolEnv is the environment a poppler program gets: not the gateway's,
// which holds provider keys and tokens a parser of untrusted files has no use
// for. PATH names the tool's own directory (a wrapper script may call its
// siblings) and LC_ALL=C keeps poppler's messages in the English
// pdfStderrSummary matches.
//
// HOME and TMPDIR are scratch, the call's private directory, removed when the
// call ends, so nothing poppler or its libraries write lands in the gateway
// user's home. The one known writer is fontconfig (pdftoppm, and pdftotext
// for some fonts, resolve non-embedded fonts through it): its user cache is
// $XDG_CACHE_HOME/fontconfig, $HOME/.cache/fontconfig when that is unset
// (fontconfig-user(5), "<cachedir prefix=\"xdg\">"), and it reads but does not
// need ~/.fonts.conf or ~/.config/fontconfig. The system configuration
// (/etc/fonts, Homebrew's etc/fonts) and the system cache fc-cache wrote at
// install time are found without HOME, so fonts still resolve; the cost of a
// fresh home is that without a system cache fontconfig rebuilds one in
// scratch on every call. Not checked against the real programs (poppler is
// not installed on the development machine).
func pdfToolEnv(bin, scratch string) []string {
	env := []string{
		"PATH=" + filepath.Dir(bin) + string(os.PathListSeparator) + "/usr/bin" + string(os.PathListSeparator) + "/bin",
		"LC_ALL=C",
		"HOME=" + scratch,
		"TMPDIR=" + scratch,
	}
	if runtime.GOOS == "windows" {
		// Windows programs need SystemRoot to start; TEMP and TMP are its
		// TMPDIR.
		if v, ok := os.LookupEnv("SystemRoot"); ok {
			env = append(env, "SystemRoot="+v)
		}
		env = append(env, "TEMP="+scratch, "TMP="+scratch, "USERPROFILE="+scratch)
	}
	return env
}

// cappedBuffer keeps at most max bytes and reports overflow once. A Write
// past the cap still claims success so the program sees no EPIPE before the
// kill lands.
type cappedBuffer struct {
	mu         sync.Mutex
	buf        bytes.Buffer
	max        int
	over       bool
	onOverflow func()
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	n := len(p)
	if room := b.max - b.buf.Len(); room < len(p) {
		if room > 0 {
			b.buf.Write(p[:room])
		}
		first := !b.over
		b.over = true
		b.mu.Unlock()
		if first && b.onOverflow != nil {
			b.onOverflow()
		}
		return n, nil
	}
	b.buf.Write(p)
	b.mu.Unlock()
	return n, nil
}

func (b *cappedBuffer) bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *cappedBuffer) overflowed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.over
}

// pdfStderrSummary turns poppler's diagnostics into one short line without
// the file's path (poppler names it in "Couldn't open file '...'"; the model
// already knows which file it asked for, and an absolute path leaks the
// layout of the machine). Message forms are poppler's Error.cc:
// "<Category>: <text>" or "<Category> (<pos>): <text>".
func pdfStderrSummary(stderr string, paths ...string) string {
	for _, p := range paths {
		if p != "" {
			stderr = strings.ReplaceAll(stderr, p, "<pdf>")
		}
	}
	var first, errLine string
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if first == "" {
			first = line
		}
		// Warnings come first and say less than the error that ends the run.
		if errLine == "" && strings.Contains(line, "Error") {
			errLine = line
		}
	}
	msg := errLine
	if msg == "" {
		msg = first
	}
	msg = neutraliseControls(strings.ToValidUTF8(msg, "�"))
	if r := []rune(msg); len(r) > 200 {
		msg = string(r[:200]) + "…"
	}
	return msg
}

// pdfFailure is what a call shows for an operating-system failure around
// poppler (a program that would not start, a private directory or copy that
// could not be made): a short text without paths. The error names the
// program's or the private directory's absolute path, which says nothing
// the model can act on and lays out the machine, so it goes only to the
// gateway log (logPDFFailure).
func pdfFailure(display, msg string, err error, paths ...string) Result {
	logPDFFailure(msg, err, paths...)
	return Fail(ClassCommandFailed, "%s: %s", display, msg)
}

// logPDFFailure logs err without paths: of a path or exec error only the
// operation and the system's reason (the path is the error's own field), and
// any of paths, the user's home and the temp directory masked in what is left.
func logPDFFailure(what string, err error, paths ...string) {
	log.Printf("tools: pdf: %s: %s", what, pdfErrorDetail(err, paths...))
}

func pdfErrorDetail(err error, paths ...string) string {
	var (
		pathErr *fs.PathError
		linkErr *os.LinkError
		execErr *exec.Error
		detail  string
	)
	switch {
	case errors.As(err, &pathErr):
		detail = pathErr.Op + ": " + pathErr.Err.Error()
	case errors.As(err, &linkErr):
		detail = linkErr.Op + ": " + linkErr.Err.Error()
	case errors.As(err, &execErr):
		detail = execErr.Err.Error()
	default:
		detail = err.Error()
	}
	for _, p := range paths {
		if p != "" {
			detail = strings.ReplaceAll(detail, p, "<path>")
		}
	}
	if home, herr := os.UserHomeDir(); herr == nil && len(home) > 1 {
		detail = strings.ReplaceAll(detail, home, "~")
	}
	if tmp := os.TempDir(); len(tmp) > 1 {
		detail = strings.ReplaceAll(detail, tmp, "<tmp>")
	}
	return detail
}

// pdfIsEncrypted reports poppler's wrong-or-missing password error
// (SecurityHandler.cc: errCommandLine "Incorrect password").
func pdfIsEncrypted(stderr string) bool {
	return strings.Contains(stderr, "Incorrect password")
}
