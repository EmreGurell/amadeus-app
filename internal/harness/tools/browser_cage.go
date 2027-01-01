package tools

import (
	"net"
	"path/filepath"
	"runtime"

	"amadeus/internal/browser"
	"amadeus/internal/harness/sandbox"
)

// BlockedIP reports an address no page may reach (WebFetch's own rule), for
// the Browser tool's proxy.
func BlockedIP(ip net.IP) bool { return isBlockedIP(ip) }

// browserReads is what Chromium reads of the system: libraries, fonts, the time
// zone and the display's colours (measured on 159 and macOS 27: a page looks
// the same, pixel for pixel, as with everything open).
var browserReads = []string{
	"/System", "/usr/lib", "/usr/share", "/Library/Fonts", "/Library/Preferences/.GlobalPreferences.plist",
	"/private/var/db/timezone", "/private/etc/localtime", "/dev",
}

// browserReadsLinux: the same on Debian. Landlock keeps other processes'
// secrets in /proc closed by itself.
var browserReadsLinux = []string{
	"/usr/lib", "/usr/share", "/lib", "/lib64", "/etc/fonts", "/etc/localtime", "/etc/ld.so.cache",
	"/etc/ssl/certs", "/etc/nsswitch.conf", "/etc/hosts", "/proc", "/sys/devices/system/cpu", "/dev/null", "/dev/urandom", "/dev/random", "/dev/zero",
}

// BrowserCagePolicy is the cage of the Browser tool's Chromium (H9.1a): the
// language servers' cage (writes only in writeRoot, the gateway's own files and
// the keychain closed) that reads nothing but the system's own files, the
// program and writeRoot, with the network open only toward the gateway's proxy
// and sealed from the system's services and every other program (H9.1e).
// Chromium runs without its own inner sandbox here, so what a broken page could
// reach is what this leaves: what this one process holds, the page's own chat.
func BrowserCagePolicy(writeRoot, managedDir string, proxyPort int) (sandbox.Policy, error) {
	policy, err := LSPCagePolicy(writeRoot, managedDir, "")
	if err != nil {
		return policy, err
	}
	// Of the managed directory only the programs: a -browser-dir that points at
	// a folder with other things in it must not open them.
	for i, r := range policy.Rules {
		if r.Op == sandbox.AllowRead && r.Value == filepath.Clean(managedDir) {
			policy.Rules[i].Value = filepath.Join(r.Value, "versions")
		}
	}
	rules := []sandbox.Rule{{Op: sandbox.DenyRead, Kind: sandbox.Subpath, Value: "/"}, {Op: sandbox.AllowRead, Kind: sandbox.Literal, Value: "/"}}
	reads := browserReads
	if runtime.GOOS == "linux" {
		reads = browserReadsLinux
	}
	for _, p := range reads {
		rules = append(rules, sandbox.Rule{Op: sandbox.AllowMeta, Kind: sandbox.Subpath, Value: p}, sandbox.Rule{Op: sandbox.AllowRead, Kind: sandbox.Subpath, Value: p})
	}
	for _, h := range HomeSpellings() {
		rules = append(rules, sandbox.Rule{Op: sandbox.DenyRead, Kind: sandbox.Subpath, Value: h})
	}
	// Chromium finds its data files by listing the directories above them; the
	// names in those directories are all this opens.
	for _, place := range []string{managedDir, writeRoot} {
		for _, p := range lspSpellings(place) {
			for dir := filepath.Dir(p); dir != string(filepath.Separator) && dir != "."; dir = filepath.Dir(dir) {
				rules = append(rules, sandbox.Rule{Op: sandbox.AllowRead, Kind: sandbox.Literal, Value: dir})
			}
		}
	}
	policy.Rules = append(rules, policy.Rules...)
	// Files on their way to a site (H9.1c-2): read, never changed. Landlock
	// cannot close a directory inside one that takes new files, which writeRoot
	// has to: there the browser could change the copies it was given.
	if runtime.GOOS != "linux" {
		for _, p := range lspSpellings(filepath.Join(writeRoot, browser.UploadsDir)) {
			policy.Rules = append(policy.Rules, sandbox.Rule{Op: sandbox.DenyWrite, Kind: sandbox.Subpath, Value: p})
		}
	}
	// The remembered logins (H9.1d): a page gets the ones it may use from the
	// gateway, the program never sees the file.
	for _, name := range browser.LoginFiles {
		for _, p := range lspSpellings(filepath.Join(managedDir, name)) {
			policy.Rules = append(policy.Rules, sandbox.Rule{Op: sandbox.DenyRead, Kind: sandbox.Literal, Value: p})
		}
	}
	program, err := browser.LoadManifest(managedDir)
	if err != nil {
		return policy, err
	}
	policy.Sealed, policy.Programs = true, []string{program.Chromium.Path}
	policy.Peers = []string{`^org[.]chromium[.]Chromium[.]MachPortRendezvousServer[.][0-9]+$`}
	policy.DenyNetwork, policy.OwnRootsOnly, policy.ProxyPort = true, true, proxyPort
	return policy, nil
}
