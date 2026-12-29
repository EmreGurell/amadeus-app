// Package cliupdate keeps the claude and codex command line programs up to
// date. The model list of a brand comes from the installed CLI itself, so an
// old CLI hides new models. Only npm global installs under a prefix the
// current user can write are updated by themselves; for anything else the
// version is shown, and a copy that did not come from a package manager can be
// renewed with the vendor's installer when the user asks for it (Install).
package cliupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"amadeus/internal/envfilter"
	"amadeus/internal/redact"
)

const (
	// InitialDelay is how long after startup the first check runs, so the
	// gateway's own start is never slowed by a network call.
	InitialDelay = 2 * time.Minute
	// CheckInterval is the pause between two full checks.
	CheckInterval = 6 * time.Hour
	// BusyRetry is when a tool that waited for running work is looked at again.
	BusyRetry = 5 * time.Minute
	// MinReleaseAge keeps a fresh release out of the machine: a hijacked
	// publish is usually pulled within its first hours.
	MinReleaseAge = 24 * time.Hour

	npmViewTimeout = 30 * time.Second
	versionTimeout = 15 * time.Second
	installTimeout = 5 * time.Minute
	maxNpmOutput   = 16 << 20
	maxReasonRunes = 300
)

// State is a tool's last known situation.
type State string

const (
	StateUpToDate  State = "up_to_date"
	StateWaiting   State = "waiting"
	StateBusy      State = "busy"
	StateUnmanaged State = "unmanaged"
	StateError     State = "error"
	StateUnknown   State = "unknown"
)

// Tool names one managed CLI.
type Tool struct {
	Command string
	Package string
	Brand   string
}

// Tools is the fixed table of managed CLIs.
var Tools = []Tool{
	{Command: "codex", Package: "@openai/codex", Brand: "codex"},
	{Command: "claude", Package: "@anthropic-ai/claude-code", Brand: "claude"},
}

// Status is what the API shows for one tool.
type Status struct {
	Tool             string    `json:"tool"`
	Package          string    `json:"package"`
	Managed          bool      `json:"managed"`
	CanInstall       bool      `json:"can_install,omitempty"`
	InstalledVersion string    `json:"installed_version,omitempty"`
	LatestVersion    string    `json:"latest_version,omitempty"`
	State            State     `json:"state"`
	Reason           string    `json:"reason,omitempty"`
	CheckedAt        time.Time `json:"checked_at,omitzero"`
	UpdatedAt        time.Time `json:"updated_at,omitzero"`
	UpdatedFrom      string    `json:"updated_from,omitempty"`
}

// ExecFunc runs a program and returns its standard output.
type ExecFunc func(ctx context.Context, path string, args []string, env []string) ([]byte, error)

// Dependencies are the seams a test replaces. Zero values mean the real thing.
type Dependencies struct {
	LookPath     func(string) (string, error)
	EvalSymlinks func(string) (string, error)
	ReadFile     func(string) ([]byte, error)
	Exec         ExecFunc
	Now          func() time.Time
	// Environ is the process environment the npm environment is cut from.
	Environ func() []string
	// Writable reports an error when the directory cannot be written by the
	// current user.
	Writable func(dir string) error
	// Busy reports running work; nothing is installed meanwhile.
	Busy func() bool
	// Install runs the vendor's own installer for the brand; nil offers none.
	Install func(ctx context.Context, brand string) error
	// OnUpdated is called with the brand after a successful install.
	OnUpdated func(brand string)
	Logf      func(format string, args ...any)

	// Zero means the package default.
	InitialDelay  time.Duration
	CheckInterval time.Duration
	BusyRetry     time.Duration
}

// Updater checks and installs; safe for concurrent use.
type Updater struct {
	deps Dependencies

	// run serializes checks and installs; mu guards only statuses so reading
	// them never waits for an install.
	run      sync.Mutex
	mu       sync.RWMutex
	statuses map[string]Status
}

func New(deps Dependencies) *Updater {
	if deps.LookPath == nil {
		deps.LookPath = exec.LookPath
	}
	if deps.EvalSymlinks == nil {
		deps.EvalSymlinks = filepath.EvalSymlinks
	}
	if deps.ReadFile == nil {
		deps.ReadFile = os.ReadFile
	}
	if deps.Exec == nil {
		deps.Exec = defaultExec
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Environ == nil {
		deps.Environ = os.Environ
	}
	if deps.Writable == nil {
		deps.Writable = dirWritable
	}
	if deps.Logf == nil {
		deps.Logf = log.Printf
	}
	if deps.InitialDelay <= 0 {
		deps.InitialDelay = InitialDelay
	}
	if deps.CheckInterval <= 0 {
		deps.CheckInterval = CheckInterval
	}
	if deps.BusyRetry <= 0 {
		deps.BusyRetry = BusyRetry
	}
	u := &Updater{deps: deps, statuses: make(map[string]Status, len(Tools))}
	for _, tool := range Tools {
		u.statuses[tool.Command] = Status{Tool: tool.Command, Package: tool.Package, State: StateUnknown}
	}
	return u
}

// Status returns the last known state of every tool.
func (u *Updater) Status() []Status {
	u.mu.RLock()
	defer u.mu.RUnlock()
	out := make([]Status, 0, len(Tools))
	for _, tool := range Tools {
		out = append(out, u.statuses[tool.Command])
	}
	return out
}

// CheckNow checks every tool right away, installs what is due and returns the
// resulting state.
func (u *Updater) CheckNow(ctx context.Context) []Status {
	u.checkTools(ctx, Tools)
	return u.Status()
}

// ErrNotOffered: Install was asked for a tool it is not offered for.
var ErrNotOffered = errors.New("cliupdate: this tool has no installer to run")

// Install renews one tool with the vendor's installer, as its last status
// offered, and returns the resulting state of every tool.
func (u *Updater) Install(ctx context.Context, command string) ([]Status, error) {
	u.run.Lock()
	defer u.run.Unlock()
	u.mu.RLock()
	prev := u.statuses[command]
	u.mu.RUnlock()
	if !prev.CanInstall || u.deps.Install == nil {
		return nil, ErrNotOffered
	}
	tool := toolByCommand(command)
	status := prev
	if u.deps.Busy != nil && u.deps.Busy() {
		status.State, status.Reason = StateBusy, "süren iş var"
	} else if err := u.deps.Install(context.WithoutCancel(ctx), tool.Brand); err != nil {
		status.State, status.Reason = StateError, "kurulamadı: "+shortText(err.Error())
	} else {
		status = u.check(context.WithoutCancel(ctx), tool)
		if status.InstalledVersion != prev.InstalledVersion {
			status.UpdatedAt, status.UpdatedFrom = u.deps.Now().UTC(), prev.InstalledVersion
			u.deps.Logf("cliupdate: %s %s -> %s (installer)", command, prev.InstalledVersion, status.InstalledVersion)
		} else if status.State == StateUnmanaged {
			status.State, status.Reason = StateUpToDate, ""
		}
		if u.deps.OnUpdated != nil {
			u.deps.OnUpdated(tool.Brand)
		}
	}
	status.CheckedAt = u.deps.Now().UTC()
	u.mu.Lock()
	u.statuses[command] = status
	u.mu.Unlock()
	return u.Status(), nil
}

// Run checks after InitialDelay, then every CheckInterval; a tool that found
// the gateway busy is looked at again after BusyRetry. It returns when ctx ends.
func (u *Updater) Run(ctx context.Context) {
	wait := u.deps.InitialDelay
	due := Tools
	for {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		u.checkTools(ctx, due)
		if ctx.Err() != nil {
			return
		}
		due = due[:0:0]
		for _, status := range u.Status() {
			if status.State == StateBusy && status.Managed {
				due = append(due, toolByCommand(status.Tool))
			}
		}
		if len(due) > 0 {
			wait = u.deps.BusyRetry
		} else {
			due, wait = Tools, u.deps.CheckInterval
		}
	}
}

func toolByCommand(command string) Tool {
	for _, tool := range Tools {
		if tool.Command == command {
			return tool
		}
	}
	return Tool{Command: command}
}

func (u *Updater) checkTools(ctx context.Context, tools []Tool) {
	u.run.Lock()
	defer u.run.Unlock()
	for _, tool := range tools {
		if ctx.Err() != nil {
			return
		}
		u.mu.RLock()
		prev := u.statuses[tool.Command]
		u.mu.RUnlock()
		status := u.check(ctx, tool)
		status.CheckedAt = u.deps.Now().UTC()
		if status.UpdatedAt.IsZero() {
			status.UpdatedAt, status.UpdatedFrom = prev.UpdatedAt, prev.UpdatedFrom
		}
		u.mu.Lock()
		u.statuses[tool.Command] = status
		u.mu.Unlock()
	}
}

var semverRe = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// check does one tool's whole pass. CheckedAt and the previous update record
// are filled in by the caller.
func (u *Updater) check(ctx context.Context, tool Tool) Status {
	st := Status{Tool: tool.Command, Package: tool.Package, State: StateUnknown}
	fail := func(prefix string, err error) Status {
		st.State = StateError
		st.Reason = prefix + shortText(err.Error())
		return st
	}

	found, err := u.deps.LookPath(tool.Command)
	if err != nil {
		st.State, st.Reason = StateUnmanaged, "program bulunamadı"
		return st
	}
	real, err := u.deps.EvalSymlinks(found)
	if err != nil {
		return fail("yol çözülemedi: ", err)
	}
	prefix, modules, ok := u.npmInstall(real, tool)
	if !ok {
		st.State, st.Reason = StateUnmanaged, "npm genel kurulumu değil"
		st.InstalledVersion = u.askVersion(ctx, found)
		st.CanInstall = u.deps.Install != nil && !fromPackageManager(real)
		return st
	}
	pkgJSON := filepath.Join(modules, filepath.FromSlash(tool.Package), "package.json")
	installed, verr := u.readVersion(pkgJSON)
	if verr == nil {
		st.InstalledVersion = installed
	}
	if err := u.deps.Writable(modules); err != nil {
		st.State, st.Reason = StateUnmanaged, "kurulum dizinine yazılamıyor"
		// On Windows the installer's folder is searched before npm's.
		st.CanInstall = u.deps.Install != nil && runtime.GOOS == "windows"
		return st
	}
	st.Managed = true
	if verr != nil {
		return fail("kurulu sürüm okunamadı: ", verr)
	}
	if !semverRe.MatchString(installed) {
		return fail("kurulu sürüm anlaşılamadı: ", errors.New(installed))
	}

	npm, err := u.deps.LookPath("npm")
	if err != nil {
		return fail("npm bulunamadı: ", err)
	}
	latest, times, err := u.latest(ctx, npm, tool.Package)
	if err != nil {
		return fail("", err)
	}
	st.LatestVersion = latest
	if !semverRe.MatchString(latest) {
		return fail("en güncel sürüm anlaşılamadı: ", errors.New(latest))
	}
	newer, err := versionGreater(latest, installed)
	if err != nil {
		return fail("", err)
	}
	if !newer {
		st.State = StateUpToDate
		return st
	}
	target, ok := pickRelease(installed, latest, times, u.deps.Now())
	if !ok {
		st.State, st.Reason = StateWaiting, "yayımlanalı 24 saat dolmadı"
		return st
	}
	if u.deps.Busy != nil && u.deps.Busy() {
		st.State, st.Reason = StateBusy, "süren iş var"
		return st
	}

	// A caller that goes away (a closed settings page, a stopping gateway) must
	// not kill npm halfway and leave a broken install behind.
	installCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), installTimeout)
	defer cancel()
	args := []string{"install", "-g", "--prefix", prefix, "--no-audit", "--no-fund", tool.Package + "@" + target}
	if _, err := u.deps.Exec(installCtx, npm, args, u.npmEnv()); err != nil {
		return fail("kurulamadı: ", err)
	}
	after, err := u.readVersion(pkgJSON)
	if err != nil {
		return fail("kurulumdan sonra sürüm okunamadı: ", err)
	}
	st.InstalledVersion = after
	if after != target {
		return fail("kurulumdan sonra sürüm beklenen değil: ", fmt.Errorf("%s, beklenen %s", after, target))
	}
	st.State = StateUpToDate
	if target != latest {
		// A newer release is still inside its waiting period.
		st.State, st.Reason = StateWaiting, "yayımlanalı 24 saat dolmadı"
	}
	st.UpdatedAt, st.UpdatedFrom = u.deps.Now().UTC(), installed
	u.deps.Logf("cliupdate: %s %s -> %s", tool.Command, installed, target)
	if u.deps.OnUpdated != nil {
		u.deps.OnUpdated(tool.Brand)
	}
	return st
}

// pickRelease is the newest N.N.N release above installed, not above latest
// and at least MinReleaseAge old. A package that publishes daily would never
// be updated if only the latest release were considered.
func pickRelease(installed, latest string, times map[string]string, now time.Time) (string, bool) {
	best := installed
	for version, stamp := range times {
		if !semverRe.MatchString(version) {
			continue
		}
		published, err := time.Parse(time.RFC3339, stamp)
		if err != nil || now.Sub(published) < MinReleaseAge {
			continue
		}
		if above, _ := versionGreater(version, latest); above {
			continue
		}
		if newer, _ := versionGreater(version, best); newer {
			best = version
		}
	}
	return best, best != installed
}

// npmInstall tells an npm global install from any other: its prefix and the
// folder that holds its packages.
func (u *Updater) npmInstall(real string, tool Tool) (prefix, modules string, ok bool) {
	if prefix, ok = npmPrefix(real, tool.Package); ok {
		return prefix, filepath.Join(prefix, "lib", "node_modules"), true
	}
	if runtime.GOOS != "windows" {
		return "", "", false
	}
	// There the packages lie beside the batch files npm makes for them.
	if prefix, ok = windowsNPMPrefix(real, tool.Command); !ok {
		return "", "", false
	}
	if _, err := u.deps.ReadFile(filepath.Join(prefix, tool.Command+".cmd")); err != nil {
		return "", "", false
	}
	modules = filepath.Join(prefix, "node_modules")
	if _, err := u.deps.ReadFile(filepath.Join(modules, filepath.FromSlash(tool.Package), "package.json")); err != nil {
		return "", "", false
	}
	return prefix, modules, true
}

// windowsNPMPrefix finds <prefix> in <prefix>\node_modules\... or, for a
// package that is a script and has no program of its own, in the batch file
// <prefix>\<command>.cmd.
func windowsNPMPrefix(realPath, command string) (string, bool) {
	lower := strings.ToLower(realPath)
	idx := strings.Index(lower, `\node_modules\`)
	if batch := `\` + command + ".cmd"; idx < 0 && strings.HasSuffix(lower, batch) {
		idx = len(lower) - len(batch)
	}
	if idx <= 0 || len(lower) != len(realPath) {
		return "", false
	}
	return realPath[:idx], true
}

// fromPackageManager: a second copy from the vendor would only get in the way
// of the one Homebrew or an app keeps up to date.
func fromPackageManager(real string) bool {
	path := strings.ToLower(filepath.ToSlash(real))
	for _, mark := range []string{"/cellar/", "/caskroom/", "/homebrew/", ".app/", "/nix/store/"} {
		if strings.Contains(path, mark) {
			return true
		}
	}
	return false
}

var saidVersionRe = regexp.MustCompile(`\b\d+\.\d+\.\d+\b`)

// askVersion is what the program says of itself, or "".
func (u *Updater) askVersion(ctx context.Context, path string) string {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	out, err := u.deps.Exec(ctx, path, []string{"--version"}, u.npmEnv())
	if err != nil {
		return ""
	}
	return saidVersionRe.FindString(string(out))
}

// npmPrefix finds <prefix> in <prefix>/lib/node_modules/<package>/...
func npmPrefix(realPath, pkg string) (string, bool) {
	sep := string(filepath.Separator)
	marker := sep + filepath.Join("lib", "node_modules", filepath.FromSlash(pkg)) + sep
	idx := strings.Index(realPath+sep, marker)
	if idx <= 0 {
		return "", false
	}
	return realPath[:idx], true
}

func (u *Updater) readVersion(pkgJSON string) (string, error) {
	data, err := u.deps.ReadFile(pkgJSON)
	if err != nil {
		return "", err
	}
	var doc struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", fmt.Errorf("package.json: %w", err)
	}
	if doc.Version == "" {
		return "", errors.New("package.json: sürüm yok")
	}
	return doc.Version, nil
}

// latest asks npm for the newest release and every release's publish time.
func (u *Updater) latest(ctx context.Context, npm, pkg string) (string, map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, npmViewTimeout)
	defer cancel()
	out, err := u.deps.Exec(ctx, npm, []string{"view", pkg, "dist-tags.latest", "time", "--json"}, u.npmEnv())
	if err != nil {
		return "", nil, fmt.Errorf("npm sorgusu başarısız: %s", shortText(err.Error()))
	}
	var doc struct {
		Latest string            `json:"dist-tags.latest"`
		Time   map[string]string `json:"time"`
	}
	if err := json.Unmarshal(out, &doc); err != nil || doc.Latest == "" {
		return "", nil, errors.New("npm çıktısı anlaşılamadı")
	}
	stamp, ok := doc.Time[doc.Latest]
	if !ok {
		return "", nil, errors.New("npm yayın zamanı vermedi")
	}
	if _, err := time.Parse(time.RFC3339, stamp); err != nil {
		return "", nil, errors.New("npm yayın zamanı anlaşılamadı")
	}
	return doc.Latest, doc.Time, nil
}

// versionGreater compares two N.N.N versions numerically.
func versionGreater(a, b string) (bool, error) {
	pa, err := parseVersion(a)
	if err != nil {
		return false, err
	}
	pb, err := parseVersion(b)
	if err != nil {
		return false, err
	}
	for i := range pa {
		if pa[i] != pb[i] {
			return pa[i] > pb[i], nil
		}
	}
	return false, nil
}

func parseVersion(v string) ([3]int, error) {
	var out [3]int
	if !semverRe.MatchString(v) {
		return out, fmt.Errorf("sürüm anlaşılamadı: %s", shortText(v))
	}
	for i, part := range strings.Split(v, ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return out, fmt.Errorf("sürüm anlaşılamadı: %s", shortText(v))
		}
		out[i] = n
	}
	return out, nil
}

// envAllow is every variable npm may see. The gateway's own secrets stay out
// of the lifecycle scripts a package can run.
var envAllow = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true, "TMPDIR": true,
	"TEMP": true, "LANG": true, "LC_ALL": true, "LC_CTYPE": true,
}

func (u *Updater) npmEnv() []string {
	var env []string
	for _, kv := range u.deps.Environ() {
		name, _, ok := strings.Cut(kv, "=")
		if ok && (envAllow[name] || runtime.GOOS == "windows" && slices.Contains(envfilter.BaseNames(), strings.ToUpper(name))) {
			env = append(env, kv)
		}
	}
	return env
}

// shortText masks secrets, flattens whitespace and keeps the last 300 runes:
// an npm failure's useful part is at its end.
func shortText(s string) string {
	s = strings.Join(strings.Fields(redact.Text(s)), " ")
	if utf8.RuneCountInString(s) <= maxReasonRunes {
		return s
	}
	r := []rune(s)
	return "…" + string(r[len(r)-maxReasonRunes:])
}

func dirWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".amadeus-write-check-*")
	if err != nil {
		return err
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

// capWriter keeps at most max bytes and drops the rest, so a runaway program
// cannot fill memory; the cut JSON then fails to parse.
type capWriter struct {
	buf bytes.Buffer
	max int
}

func (w *capWriter) Write(p []byte) (int, error) {
	if room := w.max - w.buf.Len(); room > 0 {
		w.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func defaultExec(ctx context.Context, path string, args []string, env []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = env
	stdout := &capWriter{max: maxNpmOutput}
	stderr := &capWriter{max: 64 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		if tail := strings.TrimSpace(stderr.buf.String()); tail != "" {
			return stdout.buf.Bytes(), fmt.Errorf("%w: %s", err, tail)
		}
		return stdout.buf.Bytes(), err
	}
	return stdout.buf.Bytes(), nil
}
