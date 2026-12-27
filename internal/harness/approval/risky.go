package approval

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"amadeus/internal/harness/tools"
)

// These fixed, command-position patterns are accident prevention, not a
// shell sandbox. Quoted prose is an argument, never an executable segment.
type riskyRule struct {
	name string
	re   *regexp.Regexp
}

var riskyRules = []riskyRule{
	{"git push", regexp.MustCompile(`^git push(?: |$)`)},
	{"git hard reset", regexp.MustCompile(`^git reset .*--hard(?: |$)`)},
	{"git clean", regexp.MustCompile(`^git clean(?: |$)`)},
	{"git discard", regexp.MustCompile(`^git (?:restore(?: |$)|checkout .*--(?: |$))`)},
	{"git delete branch", regexp.MustCompile(`^git branch .*-[A-Za-z]*D[A-Za-z]*(?: |$)`)},
	{"git rewrite", regexp.MustCompile(`^git (?:rebase|filter-[^ ]+)(?: |$)`)},
	{"rm", regexp.MustCompile(`^rm(?: |$)`)},
	{"sudo", regexp.MustCompile(`^sudo(?: |$)`)},
	{"remote shell/copy", regexp.MustCompile(`^(?:ssh|scp|sftp)(?: |$)`)},
	{"download", regexp.MustCompile(`^(?:curl|wget)(?: |$)`)},
	{"package publish", regexp.MustCompile(`^(?:npm|yarn|pnpm) (?:--[^ ]+ )*publish(?: |$)`)},
	{"container", regexp.MustCompile(`^(?:docker|podman)(?: |$)`)},
	{"process signal", regexp.MustCompile(`^(?:kill|pkill|killall)(?: |$)`)},
	{"launchctl", regexp.MustCompile(`^launchctl(?: |$)`)},
	{"brew remove", regexp.MustCompile(`^brew (?:uninstall|remove)(?: |$)`)},
	{"permissions", regexp.MustCompile(`^(?:chown(?: |$)|chmod .*-[A-Za-z]*R[A-Za-z]*(?: |$))`)},
	{"GitHub mutation", regexp.MustCompile(`^gh (?:pr (?:merge|close)|release|repo (?:delete|create))(?: |$)`)},
}

var remoteRsyncTarget = regexp.MustCompile(`^(?:rsync://|[^/]+:)`)

// Risky asks on an unknown shell shape as well as on a matched rule. Every
// command in a chain, heredoc expansion and command substitution is checked.
func Risky(command, workdir string) bool {
	return RiskyIn(command, workdir, "")
}

// RiskyIn is Risky for a command that starts in dir (Bash's workdir argument,
// relative to workdir or absolute) instead of the workdir itself. The start
// directory is resolved with tools.ExecDirPath - the same function Bash uses
// to pick the directory it runs in - so the command is judged from the real,
// symlink-resolved directory. A pattern, an unresolvable path, a non-directory
// or a directory outside the write root asks. Relative paths in the command
// are then resolved from that directory, not from the session root.
func RiskyIn(command, workdir, dir string) bool {
	segments, ok := riskShellSegments(command)
	return riskySegments(segments, ok, workdir, dir)
}

// riskySegments is RiskyIn after parsing; ok false means the command could
// not be analyzed, which asks.
func riskySegments(segments []shellSegment, ok bool, workdir, dir string) bool {
	if !ok {
		return true
	}
	root, err := filepath.Abs(workdir)
	if err != nil {
		return true
	}
	start, ok := bashStart(root, dir)
	if !ok {
		return true
	}
	directories := map[*shellScope]cdState{}
	for _, segment := range segments {
		cwd := shellDirectory(segment.scope, start, directories)
		// Both readings of where the shell stands (N11): a relative path is
		// judged from each.
		if riskySegment(segment, root, cwd.logical) || riskySegment(segment, root, cwd.physical) {
			return true
		}
		if len(segment.words) > 0 && segment.words[0] == "cd" {
			next, ok := cdTo(cwd, segment.words[1], root)
			if !ok {
				return true
			}
			directories[segment.scope] = next
		}
	}
	return false
}

// bashStart is where a Bash call starts: the session root, or Bash's workdir
// argument resolved the way the tool resolves it (tools.ExecDirPath). ok is
// false for a pattern, an unresolvable path, a non-directory or a directory
// outside the write root.
func bashStart(root, dir string) (cdState, bool) {
	root, err := filepath.Abs(root)
	if err != nil {
		return cdState{}, false
	}
	if dir == "" {
		return cdState{logical: root, physical: root}, true
	}
	if strings.ContainsAny(dir, "$~*?[]") {
		return cdState{}, false
	}
	joined, real, err := tools.ExecDirPath(root, dir)
	if err != nil || outsideWriteRoot(real, root, root) {
		return cdState{}, false
	}
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		return cdState{}, false
	}
	return cdState{logical: joined, physical: real}, true
}

// A scope inherits its parent's directory once; cd changes only that copy.
func shellDirectory(scope *shellScope, root cdState, directories map[*shellScope]cdState) cdState {
	if cwd, ok := directories[scope]; ok {
		return cwd
	}
	cwd := root
	if scope.parent != nil {
		cwd = shellDirectory(scope.parent, root, directories)
	}
	directories[scope] = cwd
	return cwd
}

func riskySegment(segment shellSegment, root, cwd string) bool {
	if riskyUnwrapped(segment.words, 0, cwd) {
		return true
	}
	for _, target := range segment.writes {
		if target != "/dev/null" && outsideWriteRoot(target, root, cwd) {
			return true
		}
	}
	if len(segment.words) == 0 {
		return len(segment.writes) == 0 && !segment.group
	}
	words, ok := riskCommandWords(segment.words)
	if !ok {
		return true
	}
	if words[0] == "cd" {
		return riskyDirectoryChange(segment, root, cwd)
	}
	if words[0] == "pushd" || words[0] == "popd" {
		return true
	}
	if matchesRiskyRule(words) {
		return true
	}
	if words[0] == "rsync" {
		for _, word := range words[1:] {
			if remoteRsyncTarget.MatchString(word) {
				return true
			}
		}
	}
	return riskyCopyDestination(words, root, cwd)
}

func matchesRiskyRule(words []string) bool {
	line := strings.Join(words, " ")
	for _, rule := range riskyRules {
		if rule.re.MatchString(line) {
			return true
		}
	}
	return false
}

// riskyUnwrapped is what H5.1b adds to auto_risky (decision 9). It can only
// add a question, never remove one: riskySegment still applies every earlier
// rule. It asks for a privilege program, a shell, a re-interpreter
// (reinterpretRules), a variable that steers execution, an option that
// injects configuration (optionTable exec), and looks through the
// transparent wrappers (nohup, stdbuf, time; env, command, builtin, nice and
// timeout already ask) to apply the same to the command they run. A program
// named by a path that is a symlink to a known program under another name
// (symlinkedProgram, resolved from cwd) asks too.
func riskyUnwrapped(words []string, depth int, cwd string) bool {
	if depth > maxUnwrap {
		return true
	}
	for len(words) > 0 {
		name, value, ok := envAssignment(words[0])
		if !ok {
			break
		}
		if steeringVariable(name, value) != "" {
			return true
		}
		words = words[1:]
	}
	if len(words) == 0 || words[0] == "" {
		// An empty name runs nothing (and filepath.Base would make it ".").
		return false
	}
	if strings.Contains(words[0], "/") {
		if _, ok := symlinkedProgram(words[0], cwd); ok {
			return true
		}
	}
	args := append([]string{filepath.Base(words[0])}, words[1:]...)
	name := args[0]
	if isPrivilege(name) || isShell(name) {
		return true
	}
	if _, ok := reinterprets(args); ok {
		return true
	}
	if w := wrapperFor(name); w != nil {
		i, why := w.inner(args)
		if why != "" {
			return true
		}
		if i >= len(args) {
			return false
		}
		inner := args[i:]
		if riskyUnwrapped(inner, depth+1, cwd) {
			return true
		}
		innerWords, ok := riskCommandWords(inner)
		return !ok || matchesRiskyRule(innerWords)
	}
	return optionTableFor(name) != nil && scanOptions(args).exec
}

func riskyCopyDestination(words []string, root, cwd string) bool {
	if words[0] != "mv" && words[0] != "cp" {
		return false
	}
	if len(words) < 3 {
		return true
	}
	if words[0] == "mv" {
		return riskyMovePaths(words, root, cwd)
	}
	target := words[len(words)-1]
	for i, word := range words[1:] {
		if word == "-t" || word == "--target-directory" {
			if i+2 >= len(words) {
				return true
			}
			target = words[i+2]
		}
		if strings.HasPrefix(word, "--target-directory=") {
			target = strings.TrimPrefix(word, "--target-directory=")
		}
	}
	return outsideWriteRoot(target, root, cwd)
}

// Executable paths and git's global options must not hide the actual verb.
// Dynamic command names, evaluators and unknown wrappers stay reviewable.
func riskCommandWords(words []string) ([]string, bool) {
	for len(words) > 0 && strings.Contains(words[0], "=") {
		words = words[1:]
	}
	if len(words) == 0 || strings.ContainsAny(words[0], "$~*?[]") {
		return nil, false
	}
	words = append([]string(nil), words...)
	words[0] = filepath.Base(words[0])
	switch words[0] {
	case "eval", "exec", "env", "command", "builtin", "xargs", "timeout", "nice":
		return nil, false
	case "if", "then", "else", "elif", "fi", "for", "while", "until", "do", "done", "case", "esac", "select", "function", "!", "time":
		return nil, false
	case "bash", "sh", "zsh", "ksh", "fish", "ash":
		return nil, false
	case "git", "gh", "npm", "yarn", "pnpm", "brew":
		return stripRiskCommandOptions(words)
	}
	return words, true
}

// stripRiskCommandOptions drops the leading global options so the verb is
// judged. It reads the same option table as the signature (optionTables,
// H5.1b): an option the table does not know is unknown, and asks. Options
// that inject configuration ask through riskyUnwrapped; options that change
// the target (git -C) are dropped and the verb decides, as before.
// legacyRiskSkip are the options auto_risky dropped before H5.1b (with any
// --option=value form of a known option).
var legacyRiskSkip = map[string]bool{
	"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "-R": true, "--repo": true,
	"--prefix": true, "--cwd": true, "--no-pager": true, "--silent": true,
}

func stripRiskCommandOptions(words []string) ([]string, bool) {
	t := optionTableFor(words[0])
	if t == nil {
		return words, true
	}
	i := 1
	for i < len(words) && strings.HasPrefix(words[i], "-") {
		o, ok, attached := t.match(words[i])
		// Only what auto_risky skipped before H5.1b is skipped here: the
		// table knows more options (pnpm --filter), and dropping one the
		// old check asked about would ask less.
		if !ok || !(legacyRiskSkip[words[i]] || (attached && strings.Contains(words[i], "="))) {
			return nil, false
		}
		i++
		if o.value && !attached {
			if i >= len(words) {
				return nil, false
			}
			i++
		}
	}
	return append([]string{words[0]}, words[i:]...), true
}
