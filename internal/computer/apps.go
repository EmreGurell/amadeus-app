// Package computer lets a bot look at and use the apps of the person's Mac
// (H9.1g, spec 09): one window of one allowed app at a time, never the screen.
// The window is read and pressed by CuaDriver, which holds the two macOS
// permissions; what it may be asked for is decided here, before every call.
package computer

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"amadeus/internal/appid"
	"amadeus/internal/envfilter"
)

// App is one app of this Mac. Bundle is its identity, Name what people call it.
type App struct {
	Bundle string `json:"bundle"`
	Name   string `json:"name"`
	Path   string `json:"-"`
}

// Apps is what the system knows of the apps (a test replaces it).
type Apps interface {
	Installed(ctx context.Context) ([]App, error)
	// PID is the running process of bundle; 0: not running.
	PID(ctx context.Context, bundle string) (int, error)
	// Open starts the app, or gives a running one a window, behind the others.
	Open(ctx context.Context, app App) error
	// Show brings a running app in front of the others.
	Show(ctx context.Context, app App) error
	// Person is the app in front and how long ago the person last moved or
	// typed.
	Person(ctx context.Context) (front string, idle time.Duration, err error)
}

// closedApps are the beginnings of the bundle ids no permission opens.
var closedApps = []string{
	// Its own approval cards (see also appid), and the driver.
	"app.amadeus.", "com.trycua.",
	// The person's decision (spec 09): WhatsApp is never seen.
	"net.whatsapp.", "desktop.whatsapp",
	// Browsers: the closed services are there as sites, and a window does not
	// say which one it shows. Bots have a browser of their own. The beginnings
	// also cover the sites kept as apps (…​.app.<id>, com.apple.Safari.WebApp.<id>).
	"com.apple.safari", "com.google.chrome", "org.chromium.", "com.brave.", "org.mozilla.", "com.microsoft.edgemac", "company.thebrowser.",
	"com.operasoftware.", "com.vivaldi.", "com.kagi.", "com.duckduckgo.", "app.zen-browser.", "org.torproject.", "ai.perplexity.comet", "com.openai.atlas",
	// Terminals: what is typed there runs outside every rule of the bot's.
	"com.apple.terminal", "com.googlecode.iterm2", "dev.warp.", "com.mitchellh.ghostty", "net.kovidgoyal.kitty", "org.alacritty", "io.alacritty", "com.github.wez.", "co.zeit.hyper", "org.tabby",
	"com.apple.scripteditor2", "com.apple.automator", "com.apple.shortcuts",
	// Passwords, and the settings that guard the rest.
	"com.apple.passwords", "com.apple.keychainaccess", "com.1password.", "com.agilebits.", "com.bitwarden.", "com.lastpass.", "com.dashlane.", "org.keepassxc.", "me.proton.pass", "com.markmcguill.strongbox", "in.sinew.enpass", "com.nordpass.", "com.nordsec.nordpass", "com.callpod.", "com.keepersecurity.", "com.siber.", "com.keepassium.", "com.authy.", "org.keepassx", "com.apple.localauthentication", "com.apple.systempreferences", "com.apple.systemsettings",
	// Whole other screens.
	"com.apple.screensharing", "com.apple.remotedesktop", "com.apple.activitymonitor",
}

// Closed reports whether no permission opens bundle.
func Closed(bundle string) bool {
	b := strings.ToLower(bundle)
	return b == "" || b == strings.ToLower(appid.Installed()) || slices.ContainsFunc(closedApps, func(c string) bool { return strings.HasPrefix(b, c) })
}

// fold is a name for comparing: Turkish and English case alike, one spelling.
func fold(s string) string {
	s = strings.NewReplacer("İ", "i", "I", "i", "ı", "i").Replace(norm.NFC.String(s))
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// match are the apps name means: its bundle id or name whole, else the only
// ones whose name begins with it.
func match(apps []App, name string) []App {
	want := fold(strings.TrimSuffix(strings.TrimSpace(name), ".app"))
	if want == "" {
		return nil
	}
	var whole, begins []App
	seen := map[string]bool{}
	for _, a := range apps {
		file := fold(strings.TrimSuffix(filepath.Base(a.Path), ".app"))
		key := strings.ToLower(a.Bundle)
		if seen[key] {
			continue
		}
		switch n := fold(a.Name); {
		case strings.EqualFold(a.Bundle, strings.TrimSpace(name)) || n == want || file == want:
			whole = append(whole, a)
		case len([]rune(want)) >= 3 && (strings.HasPrefix(n, want) || strings.HasPrefix(file, want)):
			begins = append(begins, a)
		default:
			continue
		}
		seen[key] = true
	}
	if len(whole) > 0 {
		return whole
	}
	return begins
}

// System is this Mac's Apps, asked with the system's own programs.
type System struct{}

const systemWait = 10 * time.Second

func system(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, systemWait)
	defer cancel()
	cmd := envfilter.CommandContext(ctx, name, args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	return out.Bytes(), err
}

func (System) Installed(ctx context.Context) ([]App, error) {
	home, _ := os.UserHomeDir()
	var paths []string
	for _, dir := range []string{"/Applications", "/System/Applications", filepath.Join(home, "Applications")} {
		for _, pattern := range []string{"*.app", "*/*.app"} {
			found, _ := filepath.Glob(filepath.Join(dir, pattern))
			paths = append(paths, found...)
		}
	}
	paths = append(paths, "/System/Library/CoreServices/Finder.app")
	paths = slices.DeleteFunc(paths, func(p string) bool { return strings.Contains(filepath.Dir(p), ".app") || strings.HasPrefix(p, "-") })
	// The names as the person sees them (Hesap Makinesi).
	out, err := system(ctx, "/usr/bin/mdls", append([]string{"-raw", "-name", "kMDItemCFBundleIdentifier", "-name", "kMDItemDisplayName"}, paths...)...)
	if err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	words := strings.Split(string(out), "\x00")
	known := err == nil && len(words) >= 2*len(paths)
	var apps []App
	for i, p := range paths {
		a := App{Path: p}
		if known {
			a.Bundle, a.Name = said(words[2*i]), strings.TrimSuffix(said(words[2*i+1]), ".app")
		}
		if a.Bundle == "" { // not indexed
			raw, err := system(ctx, "/usr/bin/plutil", "-extract", "CFBundleIdentifier", "raw", filepath.Join(p, "Contents", "Info.plist"))
			if err != nil {
				continue
			}
			a.Bundle = strings.TrimSpace(string(raw))
		}
		if a.Name == "" {
			a.Name = strings.TrimSuffix(filepath.Base(p), ".app")
		}
		if a.Bundle != "" {
			apps = append(apps, a)
		}
	}
	return apps, nil
}

func said(s string) string {
	if s = strings.TrimSpace(s); s == "(null)" {
		return ""
	}
	return s
}

var (
	reListBundle = regexp.MustCompile(`(?m)^    bundleID="([^"]+)"`)
	reListPID    = regexp.MustCompile(`(?m)^    pid = (\d+) .*\btype="Foreground"`)
	reListStart  = regexp.MustCompile(`(?m)^ *\d+\) "`)
)

func (System) PID(ctx context.Context, bundle string) (int, error) {
	out, err := system(ctx, "/usr/bin/lsappinfo", "list")
	if err != nil {
		return 0, err
	}
	return pidIn(string(out), bundle), nil
}

func pidIn(list, bundle string) int {
	at := reListStart.FindAllStringIndex(list, -1)
	for i, span := range at {
		end := len(list)
		if i+1 < len(at) {
			end = at[i+1][0]
		}
		block := list[span[0]:end]
		b, p := reListBundle.FindStringSubmatch(block), reListPID.FindStringSubmatch(block)
		if b != nil && p != nil && strings.EqualFold(b[1], bundle) {
			pid, _ := strconv.Atoi(p[1])
			return pid
		}
	}
	return 0
}

func (System) Open(ctx context.Context, app App) error {
	_, err := system(ctx, "/usr/bin/open", "-g", "-a", app.Path)
	return err
}

func (System) Show(ctx context.Context, app App) error {
	_, err := system(ctx, "/usr/bin/open", "-a", app.Path)
	return err
}

var (
	reFront = regexp.MustCompile(`(?i)bundleid(?:entifier)?"?="([^"]+)"`)
	reIdle  = regexp.MustCompile(`"HIDIdleTime" = (\d+)`)
)

func (System) Person(ctx context.Context) (string, time.Duration, error) {
	out, err := system(ctx, "/usr/sbin/ioreg", "-c", "IOHIDSystem", "-d", "4")
	if err != nil {
		return "", 0, err
	}
	idle := reIdle.FindSubmatch(out)
	if idle == nil {
		return "", 0, errors.New("computer: no idle time")
	}
	ns, err := strconv.ParseInt(string(idle[1]), 10, 64)
	if err != nil {
		return "", 0, err
	}
	asn, err := system(ctx, "/usr/bin/lsappinfo", "front")
	if err != nil {
		return "", 0, err
	}
	who, err := system(ctx, "/usr/bin/lsappinfo", "info", "-only", "bundleid", strings.Trim(string(asn), ": \n"))
	if err != nil {
		return "", 0, err
	}
	front := ""
	if m := reFront.FindSubmatch(who); m != nil {
		front = string(m[1])
	}
	return front, time.Duration(ns), nil
}
