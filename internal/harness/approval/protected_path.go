package approval

// Protected paths at the gate (H5.1e). The table is tools.ProtectedPaths, the
// one the file tools read. Here it is applied to Bash and to Write/Edit:
//
//   - a secret path (read or write) refuses the call without a card;
//   - a write to a protected path opens a once-only card; Amadeus's own
//     permission files and the harness state roots refuse the write;
//
// in every mode, over every grant: the decision is made as a rule
// (protected:<id>) right after the blocklist, at the deny rules' level, so
// the mode, a standing permission, a pre-approval and an allow rule never
// reach it.
//
// Bash: every command of the lenient view (chains, subshells, groups,
// substitutions, wrappers, `bash -c` and here-string scripts) contributes
// its plain argv words (and --opt=VALUE / -oVALUE values) and every
// redirection target, each resolved from the directory the command runs in
// (cd followed, logical and physical). A word is a write when it is an output
// redirection target or belongs to a command that is not on the H5.1d
// read-only list. ~user/… is judged against a home that is not known, a
// glob by its directory, and a relative word read after a cd that could not
// be followed three ways (components, home, start). A word whose value is
// only known when the command runs ($X, $(…)) is not resolved, and a command
// the parser cannot read keeps today's decision: this is an accident
// preventer, not a sandbox.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"amadeus/internal/harness/shellparse"
	"amadeus/internal/harness/tools"
)

// protectedRulePrefix starts the id of a decision a protected path made
// (Request.Rule, the audit line's rule). User rules may not use it.
const protectedRulePrefix = "protected:"

// allowlistFileName is the standing permission file's name next to the rules
// file in a harness state directory.
const allowlistFileName = "allowlist.json"

// maxPathWord bounds a word looked at as a path (PATH_MAX); a longer word is
// not one.
const maxPathWord = 4096

// unknownHomeMark starts a word written ~user/rest: user's home is not known
// (the user database is not asked), so rest is judged against a home that is
// not known (useUnknownHome). It holds dynamicWord, so the argv logic (the
// read-only list, wrappers) treats the word as dynamic, as before.
const unknownHomeMark = dynamicWord + "~"

// unknownBase stands for a directory that is not known (a home that is not
// known, a cd that could not be followed). It holds a NUL, so it is no real
// path and no row of the table names it.
var unknownBase = string(filepath.Separator) + "\x00?"

// ProtectedUse is one protected path a call reaches, for perms check.
type ProtectedUse struct {
	ID     string `json:"id"`
	Class  string `json:"class"`
	Access string `json:"access"`
}

// protectEvalSymlinks is filepath.EvalSymlinks; a test counts the calls.
var protectEvalSymlinks = filepath.EvalSymlinks

// protectedHit is a protected path a call reaches that decides it.
type protectedHit struct {
	row   tools.ProtectedPath
	write bool
	word  string // the path as the call names it (home expanded)
	// reads: the call may read the file's content (K4): a read tool, the
	// argument of a command that is not a name-only one (noContentPrograms),
	// an input redirection. A write redirection and Write/Edit do not.
	reads bool
	// real is a read_ask hit's file, resolved: what an approval in this turn
	// is remembered by; "" when the word names no file for certain or the file
	// does not exist (concreteFile).
	real string
	// at is where in Bash's command line the top-level command (or statement)
	// naming the path starts, for the card's parts (K2); -1 when not known.
	at int
}

func (h protectedHit) denies() bool {
	return h.row.Class == tools.PathSecret || (h.write && h.row.WriteDenied)
}

func (h protectedHit) asks() bool {
	switch h.row.Class {
	case tools.PathProtected:
		return h.write && !h.row.WriteDenied
	case tools.PathReadAsk:
		return h.reads
	}
	return false
}

func (h protectedHit) use() ProtectedUse {
	access := "read"
	if h.write && h.row.Class != tools.PathReadAsk {
		access = "write"
	}
	return ProtectedUse{ID: h.row.ID, Class: string(h.row.Class), Access: access}
}

// protectedRule turns the hits into the rule deciding the call: the first
// refusal, else the first card, else nil. One card for a call: when a write
// protection's card decides and the call also reads an env file (Edit of
// .git/.env), the card's reason names the read as well; both are once-only in
// every mode, and an approval also counts as the read's for the turn.
func protectedRule(tool string, hits []protectedHit) *Rule {
	var ask, read *protectedHit
	for i := range hits {
		h := &hits[i]
		if h.denies() {
			return h.rule(tool, RuleDeny)
		}
		if !h.asks() {
			continue
		}
		if ask == nil {
			ask = h
		}
		if read == nil && h.row.Class == tools.PathReadAsk {
			read = h
		}
	}
	if ask == nil {
		return nil
	}
	r := ask.rule(tool, RuleAsk)
	if read != nil && read != ask {
		r.Reason += "; ayrıca okuma: " + read.row.ID + ": " + read.row.Reason
	}
	return r
}

func (h protectedHit) rule(tool string, d RuleDecision) *Rule {
	word := shortenHome(h.word)
	reason := word + ": " + h.row.Reason
	if d == RuleDeny {
		class, closed := "korumalı", "bu yola yazma her modda kapalı"
		if h.row.Class == tools.PathSecret {
			class, closed = "gizli", "bu yol her modda kapalı"
		}
		reason = fmt.Sprintf("%s: %s yol (%s: %s) - %s", word, class, h.row.ID, h.row.Reason, closed)
	}
	return &Rule{ID: protectedRulePrefix + h.row.ID, Tool: tool, Decision: d, Reason: reason, protected: true,
		readAsk: h.row.Class == tools.PathReadAsk}
}

// shortenHome writes a path under the home directory as ~/… (either spelling
// of home), so the refusal, the card, perms check and the audit never show the
// home path or the user name in it. On darwin the prefix is compared without
// letter case, as the file system names it.
func shortenHome(p string) string {
	same := func(a, b string) bool { return a == b }
	if runtime.GOOS == "darwin" {
		same = strings.EqualFold
	}
	sep := string(filepath.Separator)
	for _, home := range tools.HomeSpellings() {
		if same(p, home) {
			return "~"
		}
		if prefix := home + sep; len(p) > len(prefix) && same(p[:len(prefix)], prefix) {
			return "~" + sep + p[len(prefix):]
		}
	}
	return p
}

// protectedUses lists the deciding hits once per row and access.
func protectedUses(hits []protectedHit) []ProtectedUse {
	var out []ProtectedUse
	seen := map[ProtectedUse]bool{}
	for _, h := range hits {
		if !h.denies() && !h.asks() {
			continue
		}
		u := h.use()
		if !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	return out
}

// protectedHits is what call reaches of the protected path table: Bash's
// command, or the path of a Write or Edit. Other tools: nothing (the file
// tools refuse secret paths themselves, tools.Workdir).
func (g *Gate) protectedHits(call tools.Call, req Request) []protectedHit {
	if req.External {
		return nil
	}
	tool := tools.CanonicalToolName(call.Name)
	switch tool {
	case tools.ToolBash, tools.ToolWrite, tools.ToolEdit, tools.ToolRead, tools.ToolReadMediaFile:
	default:
		return nil
	}
	var in struct {
		Command string `json:"command"`
		Workdir string `json:"workdir"`
		Path    string `json:"path"`
	}
	if json.Unmarshal(call.Input, &in) != nil {
		return nil
	}
	c := g.newProtectCheck()
	start := shellDir{logical: c.root, physical: c.root, known: c.root != ""}
	if tool == tools.ToolRead || tool == tools.ToolReadMediaFile {
		// The read tools refuse secret paths themselves (tools.Workdir);
		// here only the read_ask rows count (K4).
		if in.Path != "" {
			c.onlyReadAsk, c.reads = true, true
			c.use(in.Path, &start, false, false)
		}
		return c.hits
	}
	if tool != tools.ToolBash {
		if in.Path != "" {
			// Edit answers with a diff of the file, so it reads an env file's
			// content too (K4); Write answers with counts only.
			c.reads = tool == tools.ToolEdit
			c.use(in.Path, &start, true, false)
		}
		return c.hits
	}
	if strings.TrimSpace(in.Command) == "" {
		return nil
	}
	if in.Workdir != "" {
		// The directory the command runs in is reached first: a workdir in
		// a secret directory refuses every command.
		c.use(in.Workdir, &start, false, false)
		start = start.cd(in.Workdir)
	}
	c.origin = start
	c.script(in.Command, start, 0)
	return c.hits
}

// protectCheck is one call's check: the context it compares against
// (computed when the first path is looked at) and the hits found.
type protectCheck struct {
	g     *Gate
	root  string
	ready bool
	home  string // as given; "" when unknown
	ctx   tools.PathContext
	own   []string // the gate's own permission files, as given and resolved
	res   pathResolver
	hits  []protectedHit
	// origin is where the command starts (the root, or Bash's workdir): one
	// of the readings of a relative word once the directory is lost.
	origin shellDir
	// reads: the path being looked at may be read for its content (K4,
	// protectedHit.reads); set by the caller of use around each word.
	reads bool
	// onlyReadAsk: only read_ask rows count (a read tool's path, a word that
	// only may name an environment file: envCandidates).
	onlyReadAsk bool
	// guess: the path being looked at is only one the word may name (a glob,
	// a variable, a directory not known): an approved read of it is not
	// remembered (concreteFile).
	guess bool
	// at is the source offset of the top-level command being walked
	// (protectedHit.at); -1 outside Bash's command line.
	at int
}

func (g *Gate) newProtectCheck() *protectCheck {
	root := g.workdir
	if root == "" {
		if r, ok := g.pathAccess.(interface{ Root() string }); ok {
			root = r.Root()
		}
	}
	if root != "" {
		if abs, err := filepath.Abs(root); err == nil {
			root = abs
		}
	}
	return &protectCheck{g: g, root: root, res: pathResolver{memo: map[string]string{}}, at: -1}
}

// prepare computes the comparison context; nothing here runs for a call
// that names no path.
func (c *protectCheck) prepare() {
	if c.ready {
		return
	}
	c.ready = true
	homes := tools.HomeSpellings()
	if len(homes) > 0 {
		c.home = homes[0]
	}
	c.ctx.Homes = homes
	if c.root != "" {
		c.ctx.Roots = appendUnique(nil, c.root, c.res.resolve(c.root))
	}
}

// ownFiles are the permission files the gate knows: the allowlist, the rules
// file, their siblings by name, hooks.json among them (all live in one harness
// state directory), and the audit log, as given and resolved.
func (c *protectCheck) ownFiles() []string {
	if c.own != nil {
		return c.own
	}
	var files, dirs []string
	if c.g.allowlist != nil && c.g.allowlist.path != "" {
		files = append(files, c.g.allowlist.path)
		dirs = append(dirs, filepath.Dir(c.g.allowlist.path))
	}
	if c.g.rules != nil && c.g.rules.path != "" {
		files = append(files, c.g.rules.path)
		dirs = append(dirs, filepath.Dir(c.g.rules.path))
	}
	for _, d := range dirs {
		files = append(files, filepath.Join(d, allowlistFileName), filepath.Join(d, RulesFileName), filepath.Join(d, hooksFileName))
	}
	if c.g.auditPath != "" {
		files = append(files, c.g.auditPath)
	}
	c.own = []string{}
	for _, f := range files {
		abs, err := filepath.Abs(f)
		if err != nil {
			continue
		}
		c.own = appendUnique(c.own, filepath.Clean(abs), c.res.resolve(abs))
	}
	return c.own
}

func appendUnique(list []string, items ...string) []string {
	for _, s := range items {
		if s != "" && !containsString(list, s) {
			list = append(list, s)
		}
	}
	return list
}

// ownDirs are the directories of the gate's own permission files, as given
// (no file system call): a lexical precheck (useIfNamed) looks for a write
// under them.
func (c *protectCheck) ownDirs() []string {
	var dirs []string
	for _, f := range []string{c.allowlistPath(), c.rulesPath(), c.g.auditPath} {
		if f == "" {
			continue
		}
		if abs, err := filepath.Abs(f); err == nil {
			dirs = appendUnique(dirs, filepath.Dir(filepath.Clean(abs)))
		}
	}
	return dirs
}

func (c *protectCheck) allowlistPath() string {
	if c.g.allowlist == nil {
		return ""
	}
	return c.g.allowlist.path
}

func (c *protectCheck) rulesPath() string {
	if c.g.rules == nil {
		return ""
	}
	return c.g.rules.path
}

// use looks at one path the call names: value (home already expanded) read
// from s, as a write or a read. shellWord: value is a shell word, which is a
// path only when it looks like one (a word with blanks must start like a
// path; a URL is not one).
func (c *protectCheck) use(value string, s *shellDir, write, shellWord bool) {
	if rest, ok := strings.CutPrefix(value, unknownHomeMark); ok {
		c.useUnknownHome(rest, write)
		return
	}
	if value == "" || len(value) > maxPathWord || strings.Contains(value, dynamicWord) {
		return
	}
	if shellWord {
		if strings.Contains(value, "://") {
			return
		}
		if strings.ContainsAny(value, " \t\n") && !pathLike(value) && !tools.EnvFileName(filepath.Base(value)) {
			// An env file name with a trailing blank (".env ") still is one.
			return
		}
	}
	c.prepare()
	var lexical, physical string
	if at := shellPath(value); filepath.IsAbs(at) {
		lexical, physical = filepath.Clean(at), at
	} else {
		if !s.known {
			if s.lost {
				c.useUnknownDir(value, write)
			}
			return
		}
		lexical = filepath.Clean(filepath.Join(s.logical, value))
		physical = s.physical + string(filepath.Separator) + value
	}
	for _, p := range appendUnique(nil, lexical, c.res.resolve(physical)) {
		c.match(p, c.ctx, write, value)
		if !write {
			continue
		}
		for _, f := range c.ownFiles() {
			if tools.SamePath(f, p) {
				c.addRow("amadeus-permissions", value, p)
			}
		}
		if st, ok := c.g.pathAccess.(interface{ ProtectedStatePath(string) bool }); ok && st.ProtectedStatePath(p) {
			c.addRow("harness-state", value, p)
		}
	}
}

// match records the rows path falls under for the access (word names it): a
// write is judged by the rows that guard writing (tools.ProtectedPathForAccess
// skips read_ask), and a write that may also read the file's content (sed -i,
// Edit's diff) by the read_ask rows too - .git/.env edited is the git row's
// card and the env file's read.
func (c *protectCheck) match(p string, ctx tools.PathContext, write bool, word string) {
	if row, ok := tools.ProtectedPathForAccess(p, ctx, write); ok {
		c.add(row, write, word, p)
	}
	if write && c.reads {
		if row, ok := tools.ProtectedPathForAccess(p, ctx, false); ok && row.Class == tools.PathReadAsk {
			c.add(row, write, word, p)
		}
	}
}

// add records a hit on row for word, which names path (absolute; it holds
// unknownBase when the directory is not known).
func (c *protectCheck) add(row tools.ProtectedPath, write bool, word, path string) {
	if c.onlyReadAsk && row.Class != tools.PathReadAsk {
		return
	}
	h := protectedHit{row: row, write: write, word: word, reads: c.reads, at: c.at}
	if h.denies() || h.asks() {
		if row.Class == tools.PathReadAsk {
			h.real = c.concreteFile(path)
		}
		c.hits = append(c.hits, h)
	}
}

// concreteFile is the file an approved read of path is remembered by in this
// turn (K4): its resolved path, only when the word names one file for certain
// (not a guess: a glob, a variable, a directory not known) and that file
// exists now. "" otherwise: such a read is asked about each time.
func (c *protectCheck) concreteFile(path string) string {
	if c.guess || strings.ContainsRune(path, 0) {
		return ""
	}
	real := c.res.resolve(path)
	if info, err := os.Stat(real); err != nil || info.IsDir() {
		return ""
	}
	return real
}

func (c *protectCheck) addRow(id, word, path string) {
	if row, ok := tools.ProtectedPathByID(id); ok {
		c.add(row, true, word, path)
	}
}

// useUnknownHome judges a word written ~user/rest (rest is "user/rest"): the
// user's home is not known, so tail is judged against a home that is not
// known - the home rows hold for it (~user/.ssh, ~user/.kube, a write to
// ~user/.zshrc) and the component rows for each component. ~user alone names
// no row. Nothing is resolved: the directory is not known.
func (c *protectCheck) useUnknownHome(rest string, write bool) {
	_, tail, _ := strings.Cut(rest, "/")
	if strings.Contains(tail, dynamicWord) || len(tail) > maxPathWord {
		return
	}
	c.prepare()
	ctx := tools.PathContext{Homes: []string{unknownBase}, Roots: c.ctx.Roots}
	p := filepath.Join(unknownBase, tail)
	c.match(p, ctx, write, "~"+rest)
}

// useUnknownDir judges a relative word read from a directory that is lost
// (a dynamic cd, cd -, popd on an empty stack): it could be anywhere, so it
// is read three ways and every hit counts - by its components alone (.ssh,
// id_rsa…; not the project secret names, which hold only outside the root),
// from home, and from where the command started.
func (c *protectCheck) useUnknownDir(value string, write bool) {
	c.prepare()
	ctx := tools.PathContext{Roots: []string{unknownBase}}
	p := filepath.Join(unknownBase, value)
	c.match(p, ctx, write, value)
	// The readings from home and from the start are guesses: an approved
	// read is remembered by none of them.
	savedGuess := c.guess
	c.guess = true
	defer func() { c.guess = savedGuess }()
	if c.home != "" {
		// Read from home, the project secret names (.env, *.key…) do not
		// count: they hold only outside the session root, and ~/.env is only
		// a guess about where the lost directory is. Home counts as a root for
		// this reading so they are skipped; the home and component rows hold.
		saved := c.ctx.Roots
		c.ctx.Roots = appendUnique(append([]string(nil), saved...), tools.HomeSpellings()...)
		home := shellDir{logical: c.home, physical: c.home, known: true}
		c.use(value, &home, write, false)
		c.ctx.Roots = saved
	}
	if c.origin.known {
		origin := c.origin
		c.use(value, &origin, write, false)
	}
}

// lexicalReadings are the paths a relative or absolute value names from s
// without a file system call: the cleaned join, or the three readings of a
// lost directory.
func (c *protectCheck) lexicalReadings(value string, s *shellDir) []string {
	switch at := shellPath(value); {
	case filepath.IsAbs(at):
		return []string{filepath.Clean(at)}
	case s.known:
		return []string{filepath.Join(s.logical, value)}
	case s.lost:
		out := []string{filepath.Join(unknownBase, value)}
		for _, h := range tools.HomeSpellings() {
			out = append(out, filepath.Join(h, value))
		}
		if c.origin.known {
			out = append(out, filepath.Join(c.origin.logical, value))
		}
		return out
	}
	return nil
}

// useIfNamed is use for a value that does not look like a path (the rest of
// a short option, -oid_rsa): it is looked at in full only when a string
// check of it already names a row of the table, or a write under the gate's
// own files' directory - so an ordinary -la or -rf costs nothing.
func (c *protectCheck) useIfNamed(value string, s *shellDir, write bool) {
	if value == "" || len(value) > maxPathWord || strings.Contains(value, dynamicWord) {
		return
	}
	ctx := tools.PathContext{Homes: tools.HomeSpellings()}
	if c.root != "" {
		ctx.Roots = []string{c.root}
	}
	for _, p := range c.lexicalReadings(value, s) {
		named := false
		if _, ok := tools.ProtectedPathFor(p, ctx); ok {
			named = true
		}
		if write && !named {
			for _, d := range c.ownDirs() {
				if lexicallyWithin(d, p) {
					named = true
					break
				}
			}
		}
		if named {
			c.use(value, s, write, true)
			return
		}
	}
}

// lexicallyWithin reports whether p is dir or lies under it, by name only
// (tools.SamePath on each ancestor: case folded where the file system folds).
func lexicallyWithin(dir, p string) bool {
	for q := filepath.Clean(p); ; q = filepath.Dir(q) {
		if tools.SamePath(dir, q) {
			return true
		}
		if filepath.Dir(q) == q {
			return false
		}
	}
}

func pathLike(s string) bool {
	return strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~/") || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../")
}

// ---- where a command runs ----

// shellDir is where a shell stands: logical is $PWD (cleaned), physical the
// same directory as an unresolved path whose resolution (pathResolver) is
// where relative names are opened from. known is false when there is no
// directory to start from (no root): relative names are not judged. lost is
// set too once a cd's target cannot be followed (a dynamic word, cd -,
// pushd +N, popd on an empty stack): a relative name is then judged three
// ways (useUnknownDir). stack is pushd's directory stack, top last (followed
// only to know where popd leads; the H5.1b one-shot rule is unchanged);
// stackLost once it cannot be followed (pushd -n, popd +N…).
type shellDir struct {
	logical, physical string
	known, lost       bool
	stack             []shellDir
	stackLost         bool
}

// cd is the directory after `cd target` (target plain, home expanded); the
// stack stays.
func (s shellDir) cd(target string) shellDir {
	out := s
	target = shellPath(target)
	if filepath.IsAbs(target) {
		out.logical, out.physical, out.known, out.lost = filepath.Clean(target), target, true, false
		return out
	}
	if !s.known {
		return s
	}
	out.logical = filepath.Clean(filepath.Join(s.logical, target))
	out.physical = s.physical + string(filepath.Separator) + target
	return out
}

// lose marks the directory as not known any more.
func (s *shellDir) lose() {
	s.logical, s.physical, s.known, s.lost = "", "", false, true
}

// entry is s as a stack entry (no stack of its own).
func (s shellDir) entry() shellDir {
	return shellDir{logical: s.logical, physical: s.physical, known: s.known, lost: s.lost}
}

// moveTo stands s where e is, keeping s's stack.
func (s *shellDir) moveTo(e shellDir) {
	s.logical, s.physical, s.known, s.lost = e.logical, e.physical, e.known, e.lost
}

// pathResolver resolves symlinks in a path that may not exist: the longest
// existing prefix is resolved (filepath.EvalSymlinks) and the rest appended,
// so `link/new-file` is judged where link points. A component that does not
// resolve (missing, a loop) is kept as written. Results are memoized per
// call; each path costs at most one EvalSymlinks per component, and climbing
// stops at the first ancestor already seen.
type pathResolver struct{ memo map[string]string }

func (r *pathResolver) resolve(p string) string {
	p = filepath.FromSlash(p) // walk climbs by the system's separator
	if v, ok := r.memo[p]; ok {
		return v
	}
	out := r.walk(p)
	r.memo[p] = out
	return out
}

func (r *pathResolver) walk(p string) string {
	if real, err := protectEvalSymlinks(p); err == nil {
		return real
	}
	trimmed := strings.TrimRight(p, string(filepath.Separator))
	i := strings.LastIndexByte(trimmed, filepath.Separator)
	if i < 0 || trimmed == "" {
		return filepath.Clean(p)
	}
	parent, leaf := trimmed[:i], trimmed[i+1:]
	if parent == filepath.VolumeName(p) {
		parent += string(filepath.Separator) // "/", or C:\ rather than C:
	}
	if parent == p {
		return filepath.Clean(p)
	}
	// Join cleans: a ".." leaf walks back from where the parent really is.
	return filepath.Join(r.resolve(parent), leaf)
}

// ---- Bash: the lenient view, with directories and redirections ----

// script walks one command line run in a shell standing at start. depth
// counts the scripts opened (bash -c, eval, here-strings), as ruleView does.
func (c *protectCheck) script(command string, start shellDir, depth int) {
	script, err := shellparse.Parse(command)
	if err != nil {
		return // unanalyzable: today's decision stands
	}
	top := start
	scopes := map[int]*shellDir{}
	var scopeFor func(context []int) *shellDir
	scopeFor = func(context []int) *shellDir {
		for i := len(context) - 1; i >= 0; i-- {
			f := context[i]
			if !script.Frames[f].Kind.RunsInNewShell() {
				continue
			}
			if s, ok := scopes[f]; ok {
				return s
			}
			cp := *scopeFor(context[:i])
			scopes[f] = &cp
			return &cp
		}
		return &top
	}
	// Commands and statement frames with redirections, in source order: a
	// frame's redirection is opened before its body runs, and after the
	// commands before it (a cd among them).
	type event struct{ start, frame, command int }
	var events []event
	for i, cmd := range script.Commands {
		events = append(events, event{start: cmd.Span.Start, frame: -1, command: i})
	}
	for i, f := range script.Frames {
		if f.Kind.IsStatement() && len(f.Redirects) > 0 {
			events = append(events, event{start: f.Span.Start, frame: i, command: -1})
		}
	}
	sort.SliceStable(events, func(a, b int) bool {
		if events[a].start != events[b].start {
			return events[a].start < events[b].start
		}
		return events[a].frame >= 0 && events[b].frame < 0
	})
	for _, e := range events {
		if depth == 0 {
			c.at = e.start
		}
		if e.frame >= 0 {
			s := scopeFor(frameAncestors(script, e.frame))
			for _, r := range script.Frames[e.frame].Redirects {
				c.redirect(script, r, s)
			}
			continue
		}
		cmd := script.Commands[e.command]
		c.command(script, cmd, scopeFor(cmd.Context), depth)
	}
}

// frameAncestors is the context a statement frame sits in, outermost first.
func frameAncestors(script *shellparse.Script, f int) []int {
	var out []int
	for p := script.Frames[f].Parent; p >= 0; p = script.Frames[p].Parent {
		out = append(out, p)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func (c *protectCheck) command(script *shellparse.Script, cmd shellparse.Command, s *shellDir, depth int) {
	for _, r := range cmd.Redirects {
		c.redirect(script, r, s)
	}
	if cmd.Kind != shellparse.KindSimple || len(cmd.Words) == 0 {
		return
	}
	words := make([]string, len(cmd.Words))
	var maybeEnv []envCandidate
	for i, w := range cmd.Words {
		words[i] = dynamicWord
		if i == 0 && w.Raw == "[" {
			// test's other name: the parser reads a lone [ as a glob.
			words[i] = "["
			continue
		}
		if v, ok := c.render(script, w); ok {
			words[i] = v
			continue
		} else if dir, ok := c.globDir(script, w); ok {
			// A wildcard word: its directory is judged (word); the rest of it
			// stays unknown.
			words[i] = dir + dynamicWord
		}
		maybeEnv = append(maybeEnv, c.envCandidates(w, s)...)
	}
	c.argv(words, s, depth)
	if len(maybeEnv) > 0 {
		reads := true
		if prog := dropLeadingAssignments(words); len(prog) > 0 && !strings.Contains(prog[0], dynamicWord) {
			reads = !noContentPrograms[filepath.Base(prog[0])]
		}
		for _, e := range maybeEnv {
			c.useEnv(e, s, reads)
		}
	}
	if depth < maxUnwrap {
		for _, text := range stdinScripts(script, cmd, words) {
			c.script(text, *s, depth+1)
		}
	}
}

// redirect looks at a redirection's target: a write for the output forms, a
// read for <. Here-documents, here-strings and descriptor duplications name
// no file.
func (c *protectCheck) redirect(script *shellparse.Script, r shellparse.Redirect, s *shellDir) {
	switch r.Op {
	case "<<", "<<-", "<<<":
		return
	case ">&", "<&":
		if shellparse.IsDescriptor(r.Target) {
			return
		}
	}
	// An input redirection reads the file; <> reads it too (K4).
	reads := !r.Writes() || r.Op == "<>"
	if v, ok := c.render(script, r.Target); ok {
		saved := c.reads
		c.reads = reads
		c.use(v, s, r.Writes(), true)
		c.reads = saved
	} else if reads {
		for _, e := range c.envCandidates(r.Target, s) {
			c.useEnv(e, s, true)
		}
	}
}

// argv looks at one command's words: cd moves the shell, a wrapper's inner
// command and a script it runs are looked at in turn (unwrapStep, the
// blocklist's and the rules' view), and every other word is a path
// candidate, a write unless the command is on the read-only list.
func (c *protectCheck) argv(words []string, s *shellDir, depth int) {
	if depth > maxUnwrap {
		return
	}
	words = dropLeadingAssignments(words)
	if len(words) == 0 {
		return
	}
	switch filepath.Base(words[0]) {
	case "cd":
		c.changeDirectory(words[1:], s)
		return
	case "pushd":
		c.pushd(words[1:], s)
		return
	case "popd":
		c.popd(words[1:], s)
		return
	case "dirs":
		for _, a := range words[1:] {
			if strings.HasPrefix(a, "-") && strings.Contains(a, "c") {
				s.stack, s.stackLost = nil, false // dirs -c empties the stack
			}
		}
		return
	}
	write := !readOnlyArgv(words)
	own := words[1:]
	var inners [][]string
	var scripts []string
	if !strings.Contains(words[0], dynamicWord) {
		inners, scripts = unwrapStep(words)
	}
	for _, in := range inners {
		// A wrapper's inner command at the end of its argv is judged as
		// itself (nice cat x reads x), not as the wrapper's words.
		if n := len(in); n > 0 && n < len(words) && &in[n-1] == &words[len(words)-1] {
			own = words[1 : len(words)-n]
		}
	}
	// Whether a word may be read for its content (K4): every argument of a
	// command but a name-only one's, and cp's destination.
	// A program not known before it runs may read anything it is given.
	saved := c.reads
	base := filepath.Base(words[0])
	unknown := strings.Contains(words[0], dynamicWord)
	dest := -1
	if base == "cp" {
		dest = lastOperand(own)
	}
	for i, a := range own {
		c.reads = unknown || (!noContentPrograms[base] && i != dest)
		c.word(a, s, write)
	}
	c.reads = saved
	for _, in := range inners {
		if len(in) > 0 {
			c.argv(in, s, depth+1)
		}
	}
	if depth < maxUnwrap {
		for _, sc := range scripts {
			if !strings.Contains(sc, dynamicWord) {
				c.script(sc, *s, depth+1)
			}
		}
	}
}

// word looks at one argv word: the word itself, or an option's value. An
// option's value is --opt=VALUE, -x=VALUE or -xVALUE (attached to a short
// option); a KEY=VALUE word (dd's of=…) is looked at whole and by its VALUE.
// A VALUE gets the same home forms as a word (render already expanded $HOME
// in it; ~/ and ~user/ are expanded here). An attached -xVALUE that does not
// start like a path (-la, -rf, -oid_rsa) is looked at only when its name
// meets the table (useIfNamed). A bare option is not a path.
func (c *protectCheck) word(a string, s *shellDir, write bool) {
	if a == dynamicWord || a == "" || a == "-" || a == "--" {
		return
	}
	if dir, ok := strings.CutSuffix(a, dynamicWord); ok {
		// A wildcard word: only its directory is known.
		if !strings.HasPrefix(dir, "-") {
			c.use(dir, s, write, true)
		}
		return
	}
	if strings.HasPrefix(a, unknownHomeMark) {
		c.use(a, s, write, true)
		return
	}
	if strings.HasPrefix(a, "-") {
		if i := strings.IndexByte(a, '='); i >= 0 {
			c.use(c.expandTilde(a[i+1:]), s, write, true)
			return
		}
		if strings.HasPrefix(a, "--") || len(a) <= 2 {
			return
		}
		if rest := a[2:]; strings.ContainsAny(rest[:1], "/~.") {
			c.use(c.expandTilde(rest), s, write, true)
		} else {
			c.useIfNamed(rest, s, write)
		}
		return
	}
	// The value first: a hit there names the path the way a user reads it
	// (and shortened to ~), not as KEY=/home/….
	if i := strings.IndexByte(a, '='); i > 0 && i+1 < len(a) && !strings.ContainsRune(a[:i], filepath.Separator) {
		c.use(c.expandTilde(a[i+1:]), s, write, true)
	}
	c.use(a, s, write, true)
}

// changeDirectory follows cd: the target is reached (a read), then the shell
// stands there. No argument is home; -, a dynamic or unreadable target loses
// the directory (a ~user target is still reached first).
func (c *protectCheck) changeDirectory(args []string, s *shellDir) {
	for len(args) > 0 && (args[0] == "-L" || args[0] == "-P" || args[0] == "-e" || args[0] == "-@" || args[0] == "--") {
		args = args[1:]
	}
	if len(args) == 0 {
		c.prepare()
		if c.home == "" {
			s.lose()
			return
		}
		*s = s.cd(c.home)
		return
	}
	target := args[0]
	if strings.Contains(target, dynamicWord) || target == "-" || strings.HasPrefix(target, "+") || strings.HasPrefix(target, "-") {
		if strings.HasPrefix(target, unknownHomeMark) {
			c.use(target, s, false, true)
		}
		s.lose()
		return
	}
	c.use(target, s, false, true)
	*s = s.cd(target)
}

// pushd follows pushd DIR (the current directory is pushed, then cd DIR) and
// a bare pushd (the top two swap). pushd -n and a rotation (+N, -N) cannot
// be followed: a rotation loses the directory and the stack, -n the stack.
func (c *protectCheck) pushd(args []string, s *shellDir) {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	} else if len(args) > 0 && args[0] == "-n" {
		s.stackLost = true
		return
	}
	if len(args) == 0 {
		if s.stackLost {
			s.lose()
			return
		}
		if n := len(s.stack); n > 0 {
			top := s.stack[n-1]
			stack := append(append([]shellDir(nil), s.stack[:n-1]...), s.entry())
			s.moveTo(top)
			s.stack = stack
		}
		return // an empty stack: pushd fails, the shell stays
	}
	target := args[0]
	if strings.HasPrefix(target, "+") || strings.HasPrefix(target, "-") {
		s.lose()
		s.stackLost = true
		return
	}
	prev := s.entry()
	stack := append(append([]shellDir(nil), s.stack...), prev)
	c.changeDirectory([]string{target}, s)
	s.stack = stack
}

// popd follows a bare popd: the shell goes back to the top of the stack.
// popd on an empty or lost stack, and popd with an argument (-n, +N, -N),
// lose the directory.
func (c *protectCheck) popd(args []string, s *shellDir) {
	n := len(s.stack)
	if len(args) > 0 || s.stackLost || n == 0 {
		s.lose()
		if len(args) > 0 {
			s.stackLost = true
		}
		return
	}
	top := s.stack[n-1]
	s.stack = s.stack[: n-1 : n-1]
	s.moveTo(top)
}

// expandTilde expands a leading ~ or ~/ in an option's value to home, and
// marks ~user/… (unknownHomeMark). The shell itself expands ~ after = only in
// an assignment-like word (dd's of=~/x), never after --opt= or -o: expanding
// it everywhere errs on the safe side.
func (c *protectCheck) expandTilde(v string) string {
	if strings.HasPrefix(v, "~") && v != "~" && !strings.HasPrefix(v, "~/") {
		return dynamicWord + v
	}
	if v != "~" && !strings.HasPrefix(v, "~/") {
		return v
	}
	c.prepare()
	if c.home == "" {
		return dynamicWord
	}
	return c.home + v[1:]
}

// render is a word's value when it is known before the command runs: plain
// text, and the two home forms - a leading ~ or ~/ (bash's tilde expansion)
// and a leading $HOME or ${HOME}, quoted or not - followed by plain text.
// $HOME may also follow an option's or a KEY='s plain prefix (of=$HOME/…,
// -o$HOME/…, --file="$HOME/…"; valuePrefix). A word ~user/… whose rest is
// plain renders as unknownHomeMark + "user/…": user's home is not known.
func (c *protectCheck) render(script *shellparse.Script, w shellparse.Word) (string, bool) {
	if w.Literal() {
		return w.Value, true
	}
	switch w.Dynamic {
	case shellparse.DynTilde:
		if len(w.Parts) == 0 || w.Parts[0].Kind != shellparse.PartLit {
			return "", false
		}
		lit := w.Parts[0].Value
		if lit != "~" && !strings.HasPrefix(lit, "~/") {
			// ~user: judged against a home that is not known.
			text, ok := plainParts(w.Parts)
			if !ok {
				return "", false
			}
			return dynamicWord + text, true
		}
		rest, ok := plainParts(append([]shellparse.Part{{Kind: shellparse.PartLit, Value: lit[1:]}}, w.Parts[1:]...))
		if !ok {
			return "", false
		}
		c.prepare()
		if c.home == "" {
			return "", false
		}
		return c.home + rest, true
	case shellparse.DynParam:
		parts := w.Parts
		prefix := ""
		if len(parts) > 1 && parts[0].Kind == shellparse.PartLit && valuePrefix(parts[0].Value) {
			prefix, parts = parts[0].Value, parts[1:]
		}
		if len(parts) > 0 && parts[0].Kind == shellparse.PartDoubleQuoted {
			parts = append(append([]shellparse.Part(nil), parts[0].Parts...), parts[1:]...)
		}
		if len(parts) == 0 || parts[0].Kind != shellparse.PartParam {
			return "", false
		}
		if text := script.Source[parts[0].Span.Start:parts[0].Span.End]; text != "$HOME" && text != "${HOME}" {
			return "", false
		}
		rest, ok := plainParts(parts[1:])
		if !ok || (rest != "" && !strings.HasPrefix(rest, "/")) {
			return "", false
		}
		c.prepare()
		if c.home == "" {
			return "", false
		}
		return prefix + c.home + rest, true
	}
	return "", false
}

// valuePrefix: p, the plain text ahead of $HOME in a word, is an option's or
// a KEY='s prefix: it ends with = (of=, --file=, -x=) or is a short option
// (-o). Anything else ($X/…, a/$HOME) leaves the word dynamic.
func valuePrefix(p string) bool {
	if p == "" || strings.ContainsAny(p, `\/`) {
		return false
	}
	if strings.HasSuffix(p, "=") {
		return len(p) > 1
	}
	return len(p) == 2 && p[0] == '-' && p[1] != '-'
}

// globDir is the directory a wildcard word names before its wildcard: the
// plain text ahead of the first unquoted * ? [ or {, up to its last /, with
// the same home forms render follows. `~/.ssh/id_*` is ~/.ssh/. A word with no
// directory part (`*.go`, `~*`, `$HOME*`), a prefix that is not plain, and a
// wildcard in the directory's own name (`~/.ss*`) give nothing: known limits.
// A prefix above a protected directory (`~/*/id_rsa`) names that directory's
// parent, which is not protected.
func (c *protectCheck) globDir(script *shellparse.Script, w shellparse.Word) (string, bool) {
	k, cut := -1, 0
	for i, p := range w.Parts {
		if p.Kind != shellparse.PartLit {
			continue
		}
		if j := strings.IndexAny(p.Value, "*?[{"); j >= 0 {
			k, cut = i, j
			break
		}
	}
	if k < 0 {
		return "", false
	}
	parts := append(append([]shellparse.Part(nil), w.Parts[:k]...),
		shellparse.Part{Kind: shellparse.PartLit, Span: w.Parts[k].Span, Value: w.Parts[k].Value[:cut], Frame: -1})
	pre := shellparse.Word{Span: w.Span, Parts: parts}
	home := false
	switch first := parts[0]; {
	case first.Kind == shellparse.PartLit && strings.HasPrefix(first.Value, "~"):
		pre.Dynamic, home = shellparse.DynTilde, true
	case first.Kind == shellparse.PartParam,
		first.Kind == shellparse.PartDoubleQuoted && len(first.Parts) > 0 && first.Parts[0].Kind == shellparse.PartParam:
		pre.Dynamic, home = shellparse.DynParam, true
	default:
		text, ok := plainParts(parts)
		if !ok {
			return "", false
		}
		pre.Value = text
	}
	v, ok := c.render(script, pre)
	if !ok {
		return "", false
	}
	base := 0
	switch {
	case strings.HasPrefix(v, unknownHomeMark):
		base = len(unknownHomeMark) // ~user/…: the directory part follows the mark
	case home:
		base = len(c.home) // render expanded the home forms to c.home
	}
	if base > len(v) {
		return "", false
	}
	i := strings.LastIndexByte(v[base:], '/')
	if i < 0 {
		return "", false
	}
	return v[:base+i+1], true
}

// plainParts is the text of parts that hold no expansion and no backslash
// (an escape is left to the parser's own reading: such a word is not
// resolved).
func plainParts(parts []shellparse.Part) (string, bool) {
	var b strings.Builder
	for _, p := range parts {
		switch p.Kind {
		case shellparse.PartLit:
			if strings.ContainsRune(p.Value, '\\') {
				return "", false
			}
			b.WriteString(p.Value)
		case shellparse.PartSingleQuoted:
			b.WriteString(p.Value)
		case shellparse.PartDoubleQuoted:
			inner, ok := plainParts(p.Parts)
			if !ok {
				return "", false
			}
			b.WriteString(inner)
		default:
			return "", false
		}
	}
	return b.String(), true
}
