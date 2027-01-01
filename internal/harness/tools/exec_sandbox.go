package tools

// The Bash sandbox's policy (H5.2b): what a command may write and read, taken
// from the same boundary the file tools use. Nothing here is configuration of
// its own: the write roots are the session's, and every path rule comes from
// the protected path table (protected_paths.go), so a row added there is in
// the cage the next day.
//
// Where the cage is narrower than the file tools on purpose:
//
//   - .git is closed only at hooks/ and config (the two files that run code
//     on the user's next git command), not whole: git add and git commit must
//     keep working.
//   - The harness state directory is closed to reads as well as writes: its
//     databases hold every chat. Reads of the session's own read-only roots
//     (its spill directory, its attachments) and of its own scratch workdir
//     are reopened.
//
// A call's one-time grant (WorkdirGrantCall) is never part of this policy: it
// is a grant to one file tool call, and Bash has no such call.

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode"

	"amadeus/internal/gwtemp"
	"amadeus/internal/harness/sandbox"
)

// sandboxPolicy is the cage for a command run in this session, derived now
// from the session's current boundary. It cannot fail: a path the profile
// cannot carry (a control character) is refused when the profile is built.
func (w *Workdir) sandboxPolicy(keychain sandbox.Keychain) sandbox.Policy {
	w.mu.RLock()
	root := w.root
	var grants []string
	for r, rw := range w.grants {
		if rw {
			grants = append(grants, r)
		}
	}
	allowed := append([]string(nil), w.allowedRoots...)
	readOnly := append([]string(nil), w.readOnlyRoots...)
	protected := append([]string(nil), w.protectedRoots...)
	readOnlyOpen := append([]string(nil), w.readOnlyOpenRoots...)
	workdirOpen := append([]workdirOpening(nil), w.workdirOpenRoots...)
	stateRoots := append([]workdirOpening(nil), w.stateWriteRoots...)
	worker := w.worker
	w.mu.RUnlock()
	sort.Strings(grants)

	writeRoots := []string{root}
	writeRoots = append(writeRoots, grants...)
	var workerAllows, workerDenies []sandbox.Rule
	if worker != nil {
		// An isolated worker: its worktree (which holds root) instead of root and
		// the allowed roots. A granted folder may not be swapped for a link either.
		writeRoots, workerAllows, workerDenies = worker.cageRules()
		for _, g := range grants {
			writeRoots = append(writeRoots, g)
			workerDenies = append(workerDenies, sandbox.Rule{Op: sandbox.DenyWrite, Kind: sandbox.Literal, Value: g})
		}
		allowed = nil
	}
	boundary := resolvedRoots(allowed)
	writeRoots = append(writeRoots, narrowestRoots(boundary)...)
	if common := linkedCommonDir(root); common != "" {
		for _, b := range boundary {
			if pathWithinRoot(b, common) && !ClosedInWideRoot(allowed, b, common) {
				writeRoots = append(writeRoots, common)
				break
			}
		}
	}

	var home string
	homes := HomeSpellings()
	if len(homes) > 0 {
		home = homes[0]
	}

	policy := sandbox.Policy{WriteRoots: writeRoots, Keychain: keychain}
	if home != "" {
		policy.Home = []string{home}
	}

	policy.Rules = append(policy.Rules, workerAllows...)
	closes, reopens := w.sandboxStoreRules(root, protected, readOnly, readOnlyOpen, workdirOpen, stateRoots)
	policy.Rules = append(policy.Rules, closes...)
	policy.Rules = append(policy.Rules, reopens...)
	policy.Rules = append(policy.Rules, tableRules(home)...)
	for _, r := range writeRoots {
		policy.Rules = append(policy.Rules, gitDirRules(r)...)
	}
	policy.Rules = append(policy.Rules, workerDenies...)
	// What the gateway told the cage about itself (its own configuration, stores
	// and executable) and its private temp directory: closed under every root.
	prot := sandbox.CurrentProtection()
	policy.ProtectWrite, policy.ProtectAll = prot.Write, prot.All
	policy.Private = gwtemp.Path()
	return policy
}

// resolvedRoots are the allowed roots that exist, resolved; never "/".
func resolvedRoots(allowed []string) []string {
	var out []string
	for _, candidate := range allowed {
		resolved, err := resolveConfiguredRoot(candidate)
		if err != nil || resolved == string(filepath.Separator) {
			continue
		}
		out = append(out, resolved)
	}
	return out
}

// narrowestRoots leaves out a root that holds another one of the list. With
// "~/Documents,~" a session may work anywhere under home, but its commands
// write only in its own folder, the granted ones and ~/Documents: the wider
// root says where sessions may be opened, not what every command may change.
func narrowestRoots(roots []string) []string {
	var out []string
	for _, r := range roots {
		holdsAnother := false
		for _, other := range roots {
			if !pathsEqual(r, other) && pathWithinRoot(r, other) {
				holdsAnother = true
				break
			}
		}
		if !holdsAnother {
			out = append(out, r)
		}
	}
	return out
}

// linkedCommonDir is the main repository's git directory when root is a linked
// worktree of it, else "". A commit in the worktree writes there. The
// repository must name the worktree too (worktrees/<name>/gitdir): a .git file
// that came with a folder cannot open a directory of its choice.
func linkedCommonDir(root string) string {
	admin := linkedGitDir(root)
	if admin == "" || !strings.EqualFold(filepath.Base(filepath.Dir(admin)), "worktrees") {
		return ""
	}
	back, err := os.ReadFile(filepath.Join(admin, "gitdir"))
	if err != nil {
		return ""
	}
	named := strings.TrimSpace(string(back))
	if !filepath.IsAbs(named) {
		named = filepath.Join(admin, named)
	}
	if !pathsEqual(realOrClean(named), realOrClean(filepath.Join(root, ".git"))) {
		return ""
	}
	common := filepath.Dir(filepath.Dir(admin))
	// Both files above can be written by whoever can write next to each other;
	// what they open must still be a repository's git directory, never a folder
	// that merely holds one named "worktrees" (home, another project).
	if name := strings.ToLower(filepath.Base(common)); !strings.HasSuffix(name, ".git") {
		return ""
	}
	if head, err := os.Stat(filepath.Join(common, "HEAD")); err != nil || !head.Mode().IsRegular() {
		return ""
	}
	if objects, err := os.Stat(filepath.Join(common, "objects")); err != nil || !objects.IsDir() {
		return ""
	}
	return common
}

// sandboxStoreRules closes the harness stores the file tools keep out of
// reach (protected roots) and the state directory as a whole, then reopens
// what the session is meant to reach inside them: the same openings the file
// tools honour (protectedPath, stateWritePath), written as later rules because
// the last matching rule wins.
func (w *Workdir) sandboxStoreRules(root string, protected, readOnly, readOnlyOpen []string, workdirOpen, stateRoots []workdirOpening) (closes, reopens []sandbox.Rule) {
	closed := map[string]bool{} // store -> true when a protected root (opens only through its own openings)
	closeStore := func(store string, isProtected bool) {
		if _, dup := closed[store]; dup {
			closed[store] = closed[store] || isProtected
			return
		}
		closed[store] = isProtected
		closes = append(closes,
			sandbox.Rule{Op: sandbox.DenyWrite, Kind: sandbox.Subpath, Value: store},
			sandbox.Rule{Op: sandbox.DenyRead, Kind: sandbox.Subpath, Value: store})
	}
	for _, s := range protected {
		closeStore(s, true)
	}
	for _, o := range stateRoots {
		closeStore(o.store, false)
	}

	ids := fsIdentity{}
	stores := make([]string, 0, len(closed))
	for s := range closed {
		stores = append(stores, s)
	}
	sort.Strings(stores)
	for _, r := range readOnly {
		for _, s := range stores {
			if !pathWithinRoot(s, r) {
				continue
			}
			if closed[s] && !(containsRoot(readOnlyOpen, s) && readOnlyRootOpensStore(ids, s, r)) {
				continue
			}
			reopens = append(reopens, sandbox.Rule{Op: sandbox.AllowRead, Kind: sandbox.Subpath, Value: r})
			break
		}
	}
	reopenWorkdir := func() {
		reopens = append(reopens,
			sandbox.Rule{Op: sandbox.AllowWrite, Kind: sandbox.Subpath, Value: root},
			sandbox.Rule{Op: sandbox.AllowRead, Kind: sandbox.Subpath, Value: root})
	}
	opened := false
	for _, o := range append(append([]workdirOpening(nil), workdirOpen...), stateRoots...) {
		if !opened && o.scratch != "" && workdirOpensStore(ids, o, root) {
			reopenWorkdir()
			opened = true
		}
	}
	return closes, reopens
}

func containsRoot(roots []string, root string) bool {
	for _, r := range roots {
		if pathsEqual(r, root) {
			return true
		}
	}
	return false
}

// tableRules turns the protected path table into the rules that apply after
// everything else: secrets are closed to reads and writes, the protected
// files to writes.
func tableRules(home string) []sandbox.Rule {
	var rules []sandbox.Rule
	sshAllow := false
	for _, row := range protectedPaths {
		if row.external || row.rootOnly {
			continue
		}
		switch row.Class {
		case PathSecret:
			if row.grantedOnly {
				// The project secret names (.env, *.pem...) apply outside the
				// session root only; a path rule cannot know the root's
				// contents. The file tools still refuse them.
				continue
			}
			rules = append(rules, rowRules(row, home, true)...)
			if row.ID == "ssh" {
				sshAllow = true
			}
		case PathProtected:
			if row.WriteDenied {
				continue
			}
			if row.ID == "git" {
				rules = append(rules,
					sandbox.Rule{Op: sandbox.DenyWrite, Kind: sandbox.Regex, Value: gitWritePattern},
					sandbox.Rule{Op: sandbox.DenyWrite, Kind: sandbox.Regex, Value: gitEntryPattern},
					sandbox.Rule{Op: sandbox.DenyWrite, Kind: sandbox.Regex, Value: gitAdminPattern})
				continue
			}
			rules = append(rules, rowRules(row, home, false)...)
		}
	}
	if sshAllow {
		// ssh and git-over-ssh read these; the private keys stay closed.
		rules = append(rules,
			sandbox.Rule{Op: sandbox.AllowRead, Kind: sandbox.Regex, Value: `/\.ssh/(known_hosts[^/]*|config)$`},
			sandbox.Rule{Op: sandbox.AllowRead, Kind: sandbox.Regex, Value: publicKeyPattern()})
	}
	return rules
}

// rowRules are one table row's rules: its home paths and path components
// (and, for the private key row, its file name prefixes).
func rowRules(row ProtectedPath, home string, read bool) []sandbox.Rule {
	var rules []sandbox.Rule
	add := func(kind sandbox.Kind, value string) {
		rules = append(rules, sandbox.Rule{Op: sandbox.DenyWrite, Kind: kind, Value: value})
		if read {
			rules = append(rules, sandbox.Rule{Op: sandbox.DenyRead, Kind: kind, Value: value})
		}
	}
	if home != "" {
		for _, rel := range row.home {
			kind := sandbox.Subpath
			if row.Class == PathProtected {
				kind = sandbox.Literal
			}
			add(kind, filepath.Join(home, filepath.FromSlash(rel)))
		}
	}
	if len(row.components) > 0 {
		quoted := make([]string, len(row.components))
		for i, c := range row.components {
			quoted[i] = regexQuote(c)
		}
		add(sandbox.Regex, `/(`+strings.Join(quoted, "|")+`)(/|$)`)
	}
	if row.name != nil {
		// A name function cannot be rendered as a path rule; the one the table
		// has (private key names) is built from its prefix list.
		if row.ID == "private-key" {
			add(sandbox.Regex, `/(`+prefixAlternation()+`)[^/]*$`)
		}
	}
	return rules
}

// gitWritePattern closes the files git runs code from: hooks, config and the
// linked-worktree and submodule copies of them. Index, objects, refs, logs
// and HEAD stay writable. Letter case is folded (ciRegex): on a case-insensitive
// volume git takes .GIT for its directory, and a name that does not exist yet
// has no on-disk spelling for the kernel to canonicalise it to.
var gitWritePattern = ciRegex(`/.git/`) + `(` + ciRegex(`hooks`) + `(/|$)|` + ciRegex(`config`) + `(` + ciRegex(`.worktree`) + `)?$|` +
	ciRegex(`worktrees`) + `/[^/]+/(` + ciRegex(`hooks`) + `(/|$)|` + ciRegex(`config`) + `(` + ciRegex(`.worktree`) + `)?$)|` +
	ciRegex(`modules`) + `/.+/(` + ciRegex(`hooks`) + `(/|$)|` + ciRegex(`config`) + `(` + ciRegex(`.worktree`) + `)?$))`

// gitEntryPattern closes the .git entry itself, a directory or the pointer
// file of a linked worktree or submodule, to creating, renaming, replacing and
// unlinking. Without it `mv .git .g; write .g/hooks/x; mv .g .git` plants a
// hook under a name no other rule looks at, and a changed `gitdir:` pointer
// sends git to a directory the command made. Writes INSIDE .git are not
// matched ($ anchors the entry), so add, commit and the rest keep working.
var gitEntryPattern = ciRegex(`/.git`) + `$`

// gitAdminPattern closes what decides where git reads its config and hooks from
// in a linked worktree or a submodule: worktrees/<name>/commondir and gitdir,
// and the directories themselves (worktrees, worktrees/<name>, modules,
// modules/<name>, a submodule's own modules/<name>) to moving away, changing and moving back. The gateway and the
// user run git there outside the cage, and a config can name a program to run.
// Writes inside them (index, HEAD, logs) are not matched. A submodule whose name
// holds a slash is covered only at its first component.
var gitAdminPattern = ciRegex(`/.git/`) + `(` + ciRegex(`worktrees`) + `(/[^/]+(/(` + ciRegex(`commondir`) + `|` + ciRegex(`gitdir`) + `))?)?|` +
	ciRegex(`modules`) + `(/.+/` + ciRegex(`modules`) + `)?(/[^/]+)?)$`

// ciRegex renders s as a Seatbelt regex that matches it in any letter case:
// each letter becomes a class, every other character is escaped.
func ciRegex(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case unicode.IsLetter(r) && unicode.ToLower(r) != unicode.ToUpper(r):
			b.WriteString("[" + string(unicode.ToLower(r)) + string(unicode.ToUpper(r)) + "]")
		case strings.ContainsRune(`\.+*?()|[]{}^$`, r):
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func prefixAlternation() string {
	parts := make([]string, len(privateKeyPrefixes))
	for i, p := range privateKeyPrefixes {
		parts[i] = regexQuote(p)
	}
	return strings.Join(parts, "|")
}

// publicKeyPattern matches the .pub half of a key: anything in .ssh, or a file
// named like a key.
func publicKeyPattern() string {
	return `(/\.ssh/[^/]+|/(` + prefixAlternation() + `)[^/]*)\.pub$`
}

// regexQuote escapes the characters that mean something in a Seatbelt regex.
func regexQuote(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`\.+*?()|[]{}^$`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// gitDirRules closes hooks, config and the admin files of the git directory a root's .git FILE
// points at (a linked worktree or a separate git dir), and of the common
// directory it names: that is where the hooks every worktree runs live. A root
// whose .git is a directory is covered by the path pattern.
func gitDirRules(root string) []sandbox.Rule {
	dir := linkedGitDir(root)
	if dir == "" {
		return nil
	}
	dirs := []string{dir}
	if common, err := os.ReadFile(filepath.Join(dir, "commondir")); err == nil {
		c := strings.TrimSpace(string(common))
		if c != "" {
			if !filepath.IsAbs(c) {
				c = filepath.Join(dir, c)
			}
			dirs = append(dirs, realOrClean(c))
		}
	}
	var rules []sandbox.Rule
	seen := map[string]bool{}
	for _, d := range dirs {
		if seen[d] {
			continue
		}
		seen[d] = true
		rules = append(rules,
			sandbox.Rule{Op: sandbox.DenyWrite, Kind: sandbox.Subpath, Value: filepath.Join(d, "hooks")},
			sandbox.Rule{Op: sandbox.DenyWrite, Kind: sandbox.Literal, Value: filepath.Join(d, "config")},
			sandbox.Rule{Op: sandbox.DenyWrite, Kind: sandbox.Literal, Value: filepath.Join(d, "config.worktree")},
			// Which common directory (and config) git uses, and the directory
			// itself to being moved away, changed and moved back.
			sandbox.Rule{Op: sandbox.DenyWrite, Kind: sandbox.Literal, Value: filepath.Join(d, "commondir")},
			sandbox.Rule{Op: sandbox.DenyWrite, Kind: sandbox.Literal, Value: filepath.Join(d, "gitdir")},
			sandbox.Rule{Op: sandbox.DenyWrite, Kind: sandbox.Literal, Value: d})
	}
	return rules
}

func realOrClean(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}

// sandboxRequired is the gate for -bash-sandbox=strict: when the cage cannot
// be built the command does not run, and the model is told why. (Unsandboxed
// does not get past it: strict means no cage, no command.)
func sandboxRequired(view sandbox.View) (Result, bool) {
	if view.State == sandbox.StateUnavailable && view.Config.Mode == sandbox.Strict {
		return Fail(ClassCommandFailed, "Bash sandbox is required (-bash-sandbox=strict) but cannot be built: %s. The command was NOT run. Tell the user; do not retry.", view.Why), false
	}
	return Result{}, true
}

// withUnsandboxedNote makes the missing cage visible on a command that ran
// without it (-bash-sandbox=auto where the cage cannot be built). It is not
// silent: the gateway also logs it at start and the audit line says
// unavailable. With the sandbox off or on the result is untouched.
func withUnsandboxedNote(res Result, use cageUse) Result {
	if use.view.State != sandbox.StateUnavailable {
		return res
	}
	res.Output += fmt.Sprintf("\n[sandbox: unavailable (%s); this command ran WITHOUT the sandbox]", use.view.Why)
	return res
}

// sandboxNote is the one line appended to a failed command's result when the
// cage was on and the output shows it was the cage: "Operation not permitted"
// in the output of a command that exited non-zero (the callers check the exit
// status). The word "sandbox" alone does not count: a build log or a test name
// would send the model chasing the wrong cause. Without the note a model sees
// "Operation not permitted" from a tool it believes is fine and retries the
// same command in a loop (the complaint every comparable tool has had).
//
// It names no path: the allowed folders are the session's own, listed in the
// model's context already, and an absolute path in a tool result is a path the
// result's reader (and a screen recording) did not need. The bytes of a result
// are unchanged when the sandbox is off.
func sandboxNote(output string) string {
	return sandboxNoteIf(strings.Contains(output, sandboxDenialMarker))
}

// sandboxNoteUse is sandboxNote for a command whose call read the setting
// already: only a command that ran in the cage can have been stopped by it.
func sandboxNoteUse(use cageUse, output string) string {
	if !use.caged() {
		return ""
	}
	return sandboxNoteText(strings.Contains(output, sandboxDenialMarker))
}

// sandboxDenialMarker is what the kernel's refusal looks like in a command's output.
var sandboxDenialMarker = func() string {
	if runtime.GOOS == "linux" {
		return "Permission denied"
	}
	return "Operation not permitted"
}()

// sandboxNoteIf is sandboxNote once the caller knows whether the denial was seen.
func sandboxNoteIf(denied bool) string {
	if state, _ := sandbox.Status(); state != sandbox.StateOn {
		return ""
	}
	return sandboxNoteText(denied)
}

func sandboxNoteText(denied bool) string {
	if !denied {
		return ""
	}
	return "\n[sandbox: this command ran in a filesystem sandbox that only lets it write inside the session's folders, temporary folders and build caches, and hides secret files, " +
		"so the \"" + sandboxDenialMarker + "\" above is probably the sandbox, not a bug in the command. " +
		"Do not retry the same command as it is. If the command is needed, you may ask ONCE with the same command and unsandboxed: true; the user is asked on a card each time " +
		"and may decline, and if they decline do not ask again. Otherwise use a folder of the session or tell the user what is blocked.]"
}
