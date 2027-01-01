package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"amadeus/internal/appid"
	"amadeus/internal/gwtemp"
)

// Op is what a Rule does. Reads and writes are separate: the policy writes
// narrow and reads wide.
type Op int

const (
	AllowWrite Op = iota
	DenyWrite
	AllowRead
	DenyRead
	// AllowMeta lets a path be looked at (stat, lstat) and nothing more: the
	// directories above a reopened corner of a closed directory, which
	// realpath-like walks stat one by one (H8.4a).
	AllowMeta
)

// Kind says how a Rule's Value matches.
type Kind int

const (
	// Subpath matches the path and everything under it.
	Subpath Kind = iota
	// Literal matches exactly that path.
	Literal
	// Regex matches a fixed pattern written by the producer, never built from
	// a user-controlled path (a path goes through Subpath or Literal, which are
	// escaped): the pattern syntax is Seatbelt's, where one backslash escapes.
	Regex
)

// Rule is one line of the profile after the fixed preamble.
type Rule struct {
	Op    Op
	Kind  Kind
	Value string
}

// Policy is everything the profile is built from.
type Policy struct {
	// Home are the spellings of the user's home directory; the build caches
	// (HomeCacheDirs) are writable under each.
	Home []string
	// WriteRoots are the directories commands may write in (the session
	// root, its granted roots, the gateway's allowed roots).
	WriteRoots []string
	// Rules come after every allow above, in order; a later rule wins.
	Rules []Rule
	// Keychain: the zero value denies.
	Keychain Keychain
	// ProtectWrite are paths the gateway owns and reads at run time (its
	// configuration files and stores): closed to writes, after every rule above,
	// even under a write root. ProtectAll are closed to reads as well (account
	// credentials, TLS keys). A directory covers everything in it.
	ProtectWrite, ProtectAll []string
	// Private is the gateway's own scratch directory (gwtemp): closed to reads
	// and writes though it sits in the writable $TMPDIR.
	Private string
	// DenyNetwork closes every network operation (H8.4a: a language server has
	// no business on the network). The zero value leaves the network as it was.
	DenyNetwork bool
	// ProxyPort, with DenyNetwork, leaves one way out: TCP to this port of the
	// machine itself (H9.1a: the browser reaches the internet only through the
	// gateway's checking proxy). 0: none.
	ProxyPort int
	// LocalNetwork, with DenyNetwork, leaves this computer itself open: its ports
	// (a development server and what talks to it) but ClosedPorts, and sockets in
	// the directories commands write in. What would carry a request out for the
	// command is closed: opening an address in an app, Apple events, containers.
	LocalNetwork bool
	ClosedPorts  []int
	// OwnRootsOnly writes in WriteRoots and nowhere else: the shared scratch
	// directories (/tmp, $TMPDIR) and the home build caches stay closed. The
	// zero value is the Bash cage.
	OwnRootsOnly bool
	// Sealed closes what a program needs only to reach out of its cage (H9.1e):
	// the system's services (the pasteboard, opening apps, the keychain, ...),
	// devices, signals to and looks at other processes, shared memory by name,
	// and starting any program but Programs. The zero value leaves them open.
	Sealed bool
	// Programs, with Sealed: the files, by absolute path, that may be started.
	Programs []string
	// Peers, with Sealed: patterns of the service names its own processes find
	// each other by; everything else is refused.
	Peers []string
	// ListDirs are trees whose directories can be listed even where a rule above
	// closes them; the files in them stay closed.
	ListDirs []string
}

// HomeCacheDirs are the home-relative directories commands may write in
// because the toolchains keep their caches there. One list, here; what needs
// what. Each entry is a cache or a download area, never a place something is
// run from later: ~/go/bin, ~/.cargo/bin, ~/.rustup/toolchains, ~/.local/share
// and ~/.local/state are NOT here, because a file planted there is executed or
// read by the user's shell, an editor or a launcher outside the cage (so
// `go install`, `cargo install` and `rustup update` fail in the cage).
//
//	Library/Caches                     go build cache (GOCACHE), Homebrew, pip, SwiftPM,
//	                                   clang module caches. All of it, com.apple.* too:
//	                                   Xcode's tools keep theirs there, nothing in it is
//	                                   executed or sourced, and LaunchAgents is outside.
//	.cache                             XDG cache: pip, yarn, golangci-lint, node-gyp
//	go/pkg                             GOPATH module cache (go/pkg/mod), GOPATH build output
//	.npm                               npm's cache and logs
//	.cargo/registry, .cargo/git        cargo's crate downloads and git checkouts
//	.rustup/downloads, .rustup/tmp     rustup's download and scratch areas
//	.gradle/caches, .gradle/wrapper,   gradle's dependency and distribution caches, its daemon
//	.gradle/daemon, .gradle/native     state and native libraries. NOT ~/.gradle itself: init.d/
//	                                   and gradle.properties are read by every later build,
//	                                   outside the cage
//	.m2/repository                     maven's artifact cache. NOT ~/.m2/settings.xml
//	Library/Developer/Xcode/DerivedData  Xcode build products
var HomeCacheDirs = []string{
	"Library/Caches", ".cache", "go/pkg", ".npm", ".cargo/registry", ".cargo/git",
	".rustup/downloads", ".rustup/tmp", ".gradle/caches", ".gradle/wrapper", ".gradle/daemon", ".gradle/native",
	".m2/repository", "Library/Developer/Xcode/DerivedData",
}

// Hidden is a home-relative path commands may neither read nor write.
type Hidden struct {
	Rel string
	Why string
	// Reopen: a write root inside it is usable again (the harness keeps the
	// sessions' workspaces under ~/.amadeus).
	Reopen bool
	// Stay are children of a Reopen entry that stay closed even when a write
	// root is the entry itself or contains it (paths relative to the entry).
	Stay []string
}

// HomeHidden is the one list of home paths closed to commands, with the
// reason. Secrets that the file tools also guard (.ssh, .aws, .gnupg...) come
// from the protected path table instead; the login keychain has its own switch
// (-bash-sandbox-keychain). A project's own .env is not here: a path rule
// cannot know a project's files, and the file tools' card guards it (known
// limit).
var HomeHidden = append(installedApp(), []Hidden{
	{Rel: ".claude", Why: "agent CLI credentials, settings and transcripts"},
	{Rel: ".codex", Why: "agent CLI credentials and settings"},
	{Rel: ".gemini", Why: "agent CLI (Antigravity) credentials, settings and transcripts"},
	{Rel: ".config/git/credentials", Why: "git passwords (XDG location of .git-credentials)"},
	{Rel: ".amadeus", Why: "Amadeus's state: databases, runtime.json, secrets, backups", Reopen: true,
		Stay: []string{"secrets", "runtime.json", "run"}},
	{Rel: "Library/Cookies", Why: "browser and app cookies"},
	{Rel: "Library/Safari", Why: "Safari history, tabs and saved sessions"},
	{Rel: "Library/Mail", Why: "mail"},
	{Rel: "Library/Messages", Why: "messages"},
	{Rel: "Library/Application Support/Google", Why: "Chrome profile: cookies, saved logins"},
	{Rel: "Library/Application Support/Chromium", Why: "Chromium profile"},
	{Rel: "Library/Application Support/BraveSoftware", Why: "Brave profile"},
	{Rel: "Library/Application Support/Microsoft Edge", Why: "Edge profile"},
	{Rel: "Library/Application Support/Firefox", Why: "Firefox profile"},
	{Rel: "Library/Application Support/Arc", Why: "Arc profile"},
	{Rel: "Library/Application Support/com.operasoftware.Opera", Why: "Opera profile"},
	{Rel: "Library/Application Support/Vivaldi", Why: "Vivaldi profile"},
	{Rel: "Library/Application Support/@amadeus", Why: "the desktop app's runtime.json and logs"},
	{Rel: "Library/Application Support/app.amadeus.dev", Why: "the desktop app's own data (bundle id from tauri.conf.json)"},
	{Rel: "Library/WebKit/app.amadeus.dev", Why: "the desktop app's web storage"},
	{Rel: "Library/Application Support/app.amadeus.desktop", Why: "the released desktop app's own data (tauri.release.conf.json)"},
	{Rel: "Library/WebKit/app.amadeus.desktop", Why: "the released desktop app's web storage"},
	{Rel: "Library/Group Containers", Why: "app group data (Messages, Notes, password managers' shared stores)"},
	{Rel: "Library/Containers", Why: "sandboxed apps' data"},
}...)

// installedApp are the data directories of the app that started this gateway,
// when it was built under a bundle id of its own.
func installedApp() []Hidden {
	id := appid.Installed()
	if id == "" {
		return nil
	}
	return []Hidden{
		{Rel: "Library/Application Support/" + id, Why: "the desktop app's own data"},
		{Rel: "Library/WebKit/" + id, Why: "the desktop app's web storage"},
	}
}

// deviceLiterals are the device nodes a shell command writes to as a matter of
// course (redirects to /dev/null, the tty, file descriptors).
var deviceLiterals = []string{
	"/dev/null", "/dev/zero", "/dev/ptmx", "/dev/stdout", "/dev/stderr", "/dev/dtracehelper",
}

// privateParents is the directory holding the private directory, as written
// and as the kernel sees it ($TMPDIR is a symlink into /private on macOS).
func privateParents(private string) []string {
	parent := filepath.Dir(filepath.Clean(private))
	out := []string{parent}
	if real, err := filepath.EvalSymlinks(parent); err == nil && real != parent {
		out = append(out, real)
	}
	return out
}

// errBadPath is wrapped by every path the profile refuses.
var errBadPath = errors.New("sandbox: unusable path")

// maxInlineProfile is the size past which the profile goes through a file
// instead of the argument list.
const maxInlineProfile = 64 << 10

// Profile renders the policy as a Seatbelt profile.
func Profile(p Policy) (string, error) {
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n")
	if p.DenyNetwork {
		b.WriteString("(deny network*)\n")
		if p.ProxyPort != 0 {
			if p.ProxyPort < 1 || p.ProxyPort > 65535 {
				return "", fmt.Errorf("sandbox: bad proxy port %d", p.ProxyPort)
			}
			fmt.Fprintf(&b, "(allow network-outbound (remote ip \"localhost:%d\"))\n", p.ProxyPort)
		}
	}
	if p.LocalNetwork && !p.DenyNetwork {
		return "", errors.New("sandbox: LocalNetwork without DenyNetwork")
	}
	b.WriteString("(deny file-write*)\n")

	var roots []string
	for _, r := range p.WriteRoots {
		real, err := checkedPath(r)
		if err != nil {
			return "", err
		}
		roots = append(roots, realPath(real))
	}
	if !p.OwnRootsOnly {
		roots = append(roots, tempRoots()...)
	}
	for _, h := range p.Home {
		real, err := checkedPath(h)
		if err != nil {
			return "", err
		}
		if p.OwnRootsOnly {
			continue
		}
		real = realPath(real)
		for _, rel := range HomeCacheDirs {
			roots = append(roots, filepath.Join(real, filepath.FromSlash(rel)))
		}
	}
	allow := "(allow file-write*"
	for _, r := range dedupe(roots) {
		q, err := quote(r)
		if err != nil {
			return "", err
		}
		allow += " (subpath " + q + ")"
	}
	b.WriteString(allow + ")\n")

	b.WriteString("(allow file-write*")
	for _, d := range deviceLiterals {
		b.WriteString(" (literal \"" + d + "\")")
	}
	b.WriteString(" (subpath \"/dev/fd\") (regex #\"^/dev/tty\"))\n")

	if err := writeHidden(&b, p, roots); err != nil {
		return "", err
	}

	for _, r := range p.Rules {
		if err := writeRule(&b, r); err != nil {
			return "", err
		}
	}

	// The gateway's own files, last: a rule above that reopens a root must not
	// reopen what the gateway reads at run time.
	for _, path := range p.ProtectWrite {
		if err := writeRule(&b, Rule{Op: DenyWrite, Kind: Subpath, Value: path}); err != nil {
			return "", err
		}
	}
	for _, path := range p.ProtectAll {
		for _, op := range []Op{DenyWrite, DenyRead} {
			if err := writeRule(&b, Rule{Op: op, Kind: Subpath, Value: path}); err != nil {
				return "", err
			}
		}
	}
	if p.Private != "" {
		for _, op := range []Op{DenyWrite, DenyRead} {
			if err := writeRule(&b, Rule{Op: op, Kind: Subpath, Value: p.Private}); err != nil {
				return "", err
			}
		}
		// Other Amadeus processes of the same user (the terminal bridge, a
		// second gateway) keep their own private directory next to this one,
		// with bridge tokens in it: close every sibling by name.
		for _, parent := range privateParents(p.Private) {
			pattern := "^" + regexp.QuoteMeta(parent) + "/" + regexp.QuoteMeta(gwtemp.Prefix) + "[^/]+(/|$)"
			for _, op := range []Op{DenyWrite, DenyRead} {
				if err := writeRule(&b, Rule{Op: op, Kind: Regex, Value: pattern}); err != nil {
					return "", err
				}
			}
		}
	}

	for _, path := range p.ListDirs {
		checked, err := checkedPath(path)
		if err != nil {
			return "", err
		}
		q, err := quote(realPath(checked))
		if err != nil {
			return "", err
		}
		b.WriteString("(allow file-read* (require-all (subpath " + q + ") (vnode-type DIRECTORY)))\n")
	}

	if p.LocalNetwork {
		if err := writeLocalNetwork(&b, p, roots); err != nil {
			return "", err
		}
	}
	if p.Sealed {
		if err := writeSeal(&b, p); err != nil {
			return "", err
		}
	}
	if p.Keychain != KeychainAllow {
		if err := writeKeychainDeny(&b, p.Home); err != nil {
			return "", err
		}
	}
	return b.String(), nil
}

// socketCarriers are sockets whose owner runs programs or makes connections
// outside the cage for whoever connects.
const socketCarriers = `(/(docker|podman|containerd|colima|orbstack)[^/]*\.sock|/tmux-[0-9]+/[^/]*)$`

// writeLocalNetwork: see Policy.LocalNetwork. Measured on macOS 27
// (2026-12-31): (allow network* (local ip "localhost:*")), the form found in
// published profiles, also lets connections OUT to any address, because a
// socket not bound yet counts as local. So listening and connecting are said
// apart, connecting by its far end. The system resolver's socket is outside the
// roots: names are not looked up in the cage, which also closes that way out.
func writeLocalNetwork(b *strings.Builder, p Policy, roots []string) error {
	b.WriteString("(allow network-bind network-inbound (local ip \"localhost:*\"))\n" +
		"(allow network-outbound (remote ip \"localhost:*\"))\n")
	if len(p.ClosedPorts) > 0 {
		b.WriteString("(deny network-outbound")
		for _, port := range p.ClosedPorts {
			if port < 1 || port > 65535 {
				return fmt.Errorf("sandbox: bad closed port %d", port)
			}
			fmt.Fprintf(b, " (remote ip \"localhost:%d\")", port)
		}
		b.WriteString(")\n")
	}
	b.WriteString("(allow network*")
	for _, r := range dedupe(roots) {
		q, err := quote(r)
		if err != nil {
			return err
		}
		b.WriteString(" (subpath " + q + ")")
	}
	b.WriteString(")\n(deny network* (regex #\"" + socketCarriers + "\"))\n")
	if p.Private != "" {
		for _, parent := range privateParents(p.Private) {
			b.WriteString("(deny network* (regex #\"^" + regexp.QuoteMeta(parent) + "/" + regexp.QuoteMeta(gwtemp.Prefix) + "\"))\n")
		}
	}
	b.WriteString("(deny lsopen appleevent-send)\n(deny mach-lookup (global-name \"com.apple.nsurlsessiond\"))\n")
	return nil
}

func writeSeal(b *strings.Builder, p Policy) error {
	b.WriteString("(deny mach-lookup)\n")
	for _, pattern := range p.Peers {
		if err := checkRegex(pattern); err != nil {
			return err
		}
		b.WriteString("(allow mach-lookup (global-name-regex #\"" + pattern + "\"))\n")
	}
	b.WriteString("(deny process-exec*)\n")
	for _, program := range p.Programs {
		real, err := checkedPath(program)
		if err != nil {
			return err
		}
		q, err := quote(realPath(real))
		if err != nil {
			return err
		}
		b.WriteString("(allow process-exec* (literal " + q + "))\n")
	}
	b.WriteString("(deny appleevent-send lsopen mach-priv* iokit-open* user-preference-write ipc-posix* ipc-sysv*)\n" +
		"(deny signal process-info*)\n(allow signal process-info* (target same-sandbox))\n")
	return nil
}

// writeHidden closes HomeHidden under every spelling of home, then reopens the
// write roots that sit inside an entry marked Reopen. It comes before
// Policy.Rules, so a rule (the harness's read-only spill directory, a session's
// scratch workspace) can still open a corner of a hidden directory.
func writeHidden(b *strings.Builder, p Policy, roots []string) error {
	var homes []string
	for _, h := range p.Home {
		real, err := checkedPath(h)
		if err != nil {
			return err
		}
		homes = append(homes, real, realPath(real))
	}
	var hidden, reopenUnder, stayClosed []string
	for _, home := range dedupe(homes) {
		for _, h := range HomeHidden {
			dir := filepath.Join(home, filepath.FromSlash(h.Rel))
			hidden = append(hidden, dir)
			if h.Reopen {
				reopenUnder = append(reopenUnder, dir)
				for _, child := range h.Stay {
					stayClosed = append(stayClosed, filepath.Join(dir, child))
				}
			}
		}
	}
	if len(hidden) == 0 {
		return nil
	}
	b.WriteString("(deny file-read* file-write*")
	for _, d := range dedupe(hidden) {
		q, err := quote(d)
		if err != nil {
			return err
		}
		b.WriteString(" (subpath " + q + ")")
	}
	b.WriteString(")\n")
	for _, r := range dedupe(roots) {
		for _, under := range reopenUnder {
			if r == under || strings.HasPrefix(r, under+string(filepath.Separator)) {
				q, err := quote(r)
				if err != nil {
					return err
				}
				b.WriteString("(allow file-read* file-write* (subpath " + q + "))\n")
				break
			}
		}
	}
	// A write root may be ~/.amadeus itself; what holds credentials there is
	// closed again after the reopening (subpath covers a file too).
	if len(reopenUnder) > 0 && len(stayClosed) > 0 {
		b.WriteString("(deny file-read* file-write*")
		for _, d := range dedupe(stayClosed) {
			q, err := quote(d)
			if err != nil {
				return err
			}
			b.WriteString(" (subpath " + q + ")")
		}
		b.WriteString(")\n")
	}
	return nil
}

// writeKeychainDeny hides the login keychain: the files, and the Mach
// services the Security framework reaches securityd through. Measured on
// macOS 27 (2026-12-14): with only com.apple.SecurityServer denied,
// `security find-generic-password` stops reaching the keychain
// (SecKeychainSearchCreateFromAttributes fails); denying securityd, secd or
// security.agent changed nothing there. They are listed anyway (review round
// 1): a direct Security.framework call can take another route, and a name no
// process looks up costs nothing. com.apple.trustd* stays open: certificate
// verification of TLS connections goes through it.
func writeKeychainDeny(b *strings.Builder, home []string) error {
	var files []string
	for _, h := range home {
		real, err := checkedPath(h)
		if err != nil {
			return err
		}
		files = append(files, filepath.Join(real, "Library", "Keychains"), filepath.Join(realPath(real), "Library", "Keychains"))
	}
	if len(files) > 0 {
		b.WriteString("(deny file-read*")
		for _, f := range dedupe(files) {
			q, err := quote(f)
			if err != nil {
				return err
			}
			b.WriteString(" (subpath " + q + ")")
		}
		b.WriteString(")\n")
	}
	b.WriteString("(deny mach-lookup")
	for _, name := range keychainMachServices {
		b.WriteString(" (global-name \"" + name + "\")")
	}
	b.WriteString(")\n")
	return nil
}

// keychainMachServices are the Mach names closed in KeychainDeny mode.
var keychainMachServices = []string{
	"com.apple.SecurityServer", "com.apple.securityd", "com.apple.secd", "com.apple.security.agent",
}

func writeRule(b *strings.Builder, r Rule) error {
	var verb string
	switch r.Op {
	case AllowWrite:
		verb = "(allow file-write*"
	case DenyWrite:
		verb = "(deny file-write*"
	case AllowRead:
		verb = "(allow file-read*"
	case DenyRead:
		verb = "(deny file-read*"
	case AllowMeta:
		verb = "(allow file-read-metadata"
	default:
		return fmt.Errorf("sandbox: unknown rule op %d", r.Op)
	}
	if r.Kind == Regex {
		if err := checkRegex(r.Value); err != nil {
			return err
		}
		b.WriteString(verb + " (regex #\"" + r.Value + "\"))\n")
		return nil
	}
	real, err := checkedPath(r.Value)
	if err != nil {
		return err
	}
	// An allow names where the kernel will look: the resolved path. A deny
	// also names the path as given and its parent-resolved spelling, so
	// replacing or unlinking a symlink that points at a protected file is
	// refused too.
	spellings := []string{realPath(real)}
	if r.Op == DenyWrite || r.Op == DenyRead {
		spellings = append(spellings, real, filepath.Join(realPath(filepath.Dir(real)), filepath.Base(real)))
	}
	kind := "subpath"
	if r.Kind == Literal {
		kind = "literal"
	}
	b.WriteString(verb)
	for _, s := range dedupe(spellings) {
		q, err := quote(s)
		if err != nil {
			return err
		}
		b.WriteString(" (" + kind + " " + q + ")")
	}
	b.WriteString(")\n")
	return nil
}

// checkedPath cleans an absolute path and refuses anything that could end the
// profile's string early or smuggle a line: control characters, NUL, invalid
// UTF-8.
func checkedPath(p string) (string, error) {
	if p == "" || !filepath.IsAbs(p) {
		return "", fmt.Errorf("%w: %q is not absolute", errBadPath, p)
	}
	if err := checkChars(p); err != nil {
		return "", err
	}
	return filepath.Clean(p), nil
}

func checkChars(s string) error {
	if !utf8.ValidString(s) {
		return fmt.Errorf("%w: %q is not valid UTF-8", errBadPath, s)
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == ' ' || r == ' ' {
			return fmt.Errorf("%w: %q has a control character", errBadPath, s)
		}
	}
	return nil
}

// checkRegex accepts the producer's fixed patterns: no control characters
// and no double quote (the pattern sits inside #"...").
func checkRegex(s string) error {
	if s == "" {
		return fmt.Errorf("%w: empty regex", errBadPath)
	}
	if err := checkChars(s); err != nil {
		return err
	}
	if strings.ContainsRune(s, '"') {
		return fmt.Errorf("%w: regex %q has a double quote", errBadPath, s)
	}
	return nil
}

// quote renders s as an SBPL string literal. checkedPath already refused the
// characters that cannot be escaped.
func quote(s string) (string, error) {
	if err := checkChars(s); err != nil {
		return "", err
	}
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`, nil
}

// realPath resolves symlinks in the deepest existing ancestor of p and appends
// the rest, so a path that does not exist yet (a file about to be created) is
// still named the way the kernel will see it (/var/... is /private/var/...).
func realPath(p string) string {
	p = filepath.Clean(p)
	rest := ""
	for cur := p; ; cur = filepath.Dir(cur) {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(real, rest)
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		if filepath.Dir(cur) == cur {
			return p
		}
	}
}

// tempRoots are the writable scratch locations: the user's $TMPDIR (and its
// sibling cache directory, where clang's module cache goes), /tmp and
// /var/tmp, by their real names.
func tempRoots() []string {
	roots := []string{"/private/tmp", "/private/var/tmp"}
	if t := os.TempDir(); t != "" && filepath.IsAbs(t) && checkChars(t) == nil {
		real := realPath(t)
		roots = append(roots, real)
		// macOS keeps per-user caches in .../C next to .../T ($TMPDIR).
		if filepath.Base(real) == "T" {
			roots = append(roots, filepath.Join(filepath.Dir(real), "C"))
		}
	}
	return roots
}

func dedupe(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := in[:0:0]
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
