// Package sandbox runs the Bash tool's commands inside a macOS Seatbelt cage
// (H5.2b). It knows nothing about harness sessions: the caller turns a session
// into a Policy (ordered path rules) and Wrap turns the policy plus a shell
// command into the argv that starts the command under sandbox-exec.
//
// The cage is allow-by-default with narrow writes: every file write is denied
// except the roots the policy names, temp directories and build caches. Rules
// after those allows (state directories, secrets, .git/hooks, agent configs)
// win over them: Seatbelt applies the LAST matching rule, which is why the
// order of Policy.Rules is part of its meaning.
//
// The network is open unless the person limits it to a list of sites (H5.2c,
// network.go). This is not a security boundary against
// a hostile user; it stops accidents and a model that reads a secret or
// rewrites a hook because a web page told it to.
package sandbox

import (
	"fmt"
	"strings"
	"sync"
)

// Mode is the gateway's -bash-sandbox setting.
type Mode string

const (
	// Off runs commands exactly as before this package existed.
	Off Mode = "off"
	// Auto uses the cage when it can be built and runs without it, loudly,
	// when it cannot.
	Auto Mode = "auto"
	// Strict refuses to run a command when the cage cannot be built.
	Strict Mode = "strict"
)

// ParseMode reads a flag value; empty is Off.
func ParseMode(s string) (Mode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "off":
		return Off, nil
	case "auto":
		return Auto, nil
	case "strict":
		return Strict, nil
	}
	return Off, fmt.Errorf("sandbox: unknown mode %q (want off, auto or strict)", s)
}

// Keychain is the -bash-sandbox-keychain setting.
type Keychain string

const (
	// KeychainDeny hides the login keychain from commands (the zero value's
	// meaning: an unset policy is the safe one).
	KeychainDeny Keychain = "deny"
	// KeychainAllow leaves the keychain reachable.
	KeychainAllow Keychain = "allow"
)

// ParseKeychain reads a flag value; empty is deny.
func ParseKeychain(s string) (Keychain, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "deny":
		return KeychainDeny, nil
	case "allow":
		return KeychainAllow, nil
	}
	return KeychainDeny, fmt.Errorf("sandbox: unknown keychain mode %q (want deny or allow)", s)
}

// Config is the process-wide setting, fixed at gateway start.
type Config struct {
	Mode     Mode
	Keychain Keychain
}

// Protection is what the gateway tells the cage about itself at start: paths it
// owns and reads at run time. They are closed under every write root, so a
// command in a folder that contains the gateway's configuration (the gateway
// may run from the very repository the chat works in) cannot rewrite it.
type Protection struct {
	// Write: closed to writes, readable (configuration files, stores, the
	// launcher scripts and the build output named by -bash-sandbox-protect, the
	// gateway executable's directory).
	Write []string
	// All: closed to reads and writes (account credentials, TLS keys).
	All []string
}

// SetProtection sets the process-wide protection; the gateway calls it once at
// start, before the first command.
func SetProtection(p Protection) {
	mu.Lock()
	defer mu.Unlock()
	prot = Protection{Write: append([]string(nil), p.Write...), All: append([]string(nil), p.All...)}
}

// CurrentProtection returns the protection (copies, safe to keep).
func CurrentProtection() Protection {
	mu.RLock()
	defer mu.RUnlock()
	return Protection{Write: append([]string(nil), prot.Write...), All: append([]string(nil), prot.All...)}
}

// State is what the audit trail records for a command.
type State string

const (
	StateOff         State = "off"
	StateOn          State = "on"
	StateUnavailable State = "unavailable"
)

var (
	mu     sync.RWMutex
	cfg    Config
	prot   Protection
	avail  bool
	reason string
	source SettingSource

	// probe decides, once per Configure, whether a cage can be built here.
	probe = probeSystem
)

// Configure sets the process-wide setting at gateway start. The availability
// probe runs in EVERY mode, off included (H5.2e): the answer is kept, so a mode
// switched from off to auto while the gateway runs needs no restart and no
// second probe. The probe is a no-op command under a trivial profile, cheap.
func Configure(c Config) {
	if c.Mode == "" {
		c.Mode = Off
	}
	mu.RLock()
	p := probe
	mu.RUnlock()
	ok, why := p()
	mu.Lock()
	cfg, avail, reason = c, ok, why
	mu.Unlock()
}

// SetMode changes the mode while the gateway runs. It takes effect from the
// next command: every command reads the mode once (Status, Current) before it
// starts, and a command already running is not touched. The probe is not run
// again; Configure's answer stands.
func SetMode(m Mode) {
	if m == "" {
		m = Off
	}
	mu.Lock()
	cfg.Mode = m
	mu.Unlock()
}

// Available is the start-up probe's answer, whatever the mode: whether a cage
// can be built here, and why not when it cannot.
func Available() (bool, string) {
	mu.RLock()
	defer mu.RUnlock()
	return avail, reason
}

// View is the setting and what it means here, read together under one lock: a
// command reads it once, so a mode switched while it starts cannot give it half
// of one answer and half of the other.
type View struct {
	Config Config
	State  State
	// Why is the reason the cage cannot be built (State unavailable only).
	Why string
}

// Snapshot returns the mode, its keychain setting and the resulting state.
func Snapshot() View {
	mu.RLock()
	defer mu.RUnlock()
	c := cfg
	if c.Mode == "" {
		c.Mode = Off
	}
	switch {
	case c.Mode == Off:
		return View{Config: c, State: StateOff}
	case avail:
		return View{Config: c, State: StateOn}
	}
	return View{Config: c, State: StateUnavailable, Why: reason}
}

// SettingSource says where the mode in force came from.
type SettingSource string

const (
	SourceDefault SettingSource = "default"
	SourceFlag    SettingSource = "flag"
	SourceSetting SettingSource = "setting"
)

// SetSource records where the mode came from (the gateway sets it at start and
// when the setting changes); Source reads it.
func SetSource(s SettingSource) {
	mu.Lock()
	source = s
	mu.Unlock()
}

// Source is where the mode in force came from; default until told otherwise.
func Source() SettingSource {
	mu.RLock()
	defer mu.RUnlock()
	if source == "" {
		return SourceDefault
	}
	return source
}

// Current returns the setting.
func Current() Config {
	mu.RLock()
	defer mu.RUnlock()
	if cfg.Mode == "" {
		return Config{Mode: Off, Keychain: cfg.Keychain}
	}
	return cfg
}

// Status is what a command run now would get: StateOff (no cage wanted),
// StateOn, or StateUnavailable with the reason the cage cannot be built.
func Status() (State, string) {
	mu.RLock()
	defer mu.RUnlock()
	switch {
	case cfg.Mode == "" || cfg.Mode == Off:
		return StateOff, ""
	case avail:
		return StateOn, ""
	}
	return StateUnavailable, reason
}

// SetProbeForTest replaces the availability probe and returns the restore
// function. Tests only.
func SetProbeForTest(f func() (bool, string)) (restore func()) {
	mu.Lock()
	old := probe
	probe = f
	mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { mu.Lock(); probe = old; mu.Unlock() }) }
}
