package approval

// Permission rules that carry their own tests (H5.1c).
//
// A rule says "this command is always refused / always asked / always let
// through". Each one carries examples it must match and must not match, and
// those examples are run through the same evaluation the gate uses (parse,
// unwrap, word prefix) when the rule is loaded: a rule whose examples do not
// hold is not loaded at all. The order is fixed and does not depend on how
// specific a rule is: blocklist, then deny, then ask, then allow, then the
// flow before rules (standing permission, mode, card).
//
// Like the blocklist this is an accident preventer, not a security boundary:
// a command the parser cannot analyze, a program called by a path, or a word
// whose value is only known when it runs is not matched by deny or ask.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"amadeus/internal/harness/shellparse"
	"amadeus/internal/harness/tools"
)

// RulesFileName is the user's rule file, kept next to allowlist.json in the
// harness state directory.
const RulesFileName = "rules.json"

// rulesFileVersion is the only file version this build reads.
const rulesFileVersion = 1

// maxRulesFileSize keeps the per-call reload cheap; a larger file is ignored
// with a warning.
const maxRulesFileSize = 1 << 20

// RuleDecision is what a rule decides.
type RuleDecision string

const (
	// RuleAllow lets a call through like a standing permission would, and
	// only where one could (see Gate.permittedBy).
	RuleAllow RuleDecision = "allow"
	// RuleAsk opens a once-only card in every mode, over any grant.
	RuleAsk RuleDecision = "ask"
	// RuleDeny refuses the call without a card in every mode, over any grant.
	RuleDeny RuleDecision = "deny"
)

// Rule is one permission rule, the same shape in Go and in rules.json.
type Rule struct {
	// ID names the rule in audit lines, refusals, cards and warnings.
	ID string `json:"id"`
	// Tool is the tool the rule applies to, as the gate names it (legacy
	// names are canonicalized: bash is Bash).
	Tool string `json:"tool"`
	// Prefix is, for Bash only, a word prefix of the command's argv after
	// quote removal, wrapper opening and the known global options the H5.1b
	// signature skips (git --no-pager log reads as git log). The program
	// word must be the exact name: /usr/bin/git is not git. Other tools take
	// no prefix; the rule covers every call of the tool, so only deny and ask
	// are allowed there (allow comes with path patterns).
	Prefix   []string     `json:"prefix,omitempty"`
	Decision RuleDecision `json:"decision"`
	// Reason is shown to the model (deny) and on the card (ask).
	Reason string `json:"reason,omitempty"`
	// Match are commands the rule must match, NotMatch commands it must not
	// (Bash only).
	Match    []string `json:"match,omitempty"`
	NotMatch []string `json:"not_match,omitempty"`

	// protected marks the rule a protected path made (H5.1e, protectedRule):
	// never loaded from a file, its id starts with protected:.
	protected bool
	// readAsk marks a protected rule of the read_ask class (K4): the card
	// is for reading a file, not for a write.
	readAsk bool
}

// builtinRules is the rule table shipped with the gate: same type, same
// validation (TestBuiltinRulesCarryTheirOwnTests runs every example). It is
// empty on purpose in H5.1c: the blocklist and riskyRules stay where they are,
// and no built-in rule may change a decision in this slice.
var builtinRules = []Rule{}

// RuleIssue is a rule that was not loaded, and why.
type RuleIssue struct {
	// Index is the rule's position in its table or file.
	Index  int    `json:"index"`
	ID     string `json:"id,omitempty"`
	Reason string `json:"reason"`
}

func (i RuleIssue) String() string {
	if i.ID != "" {
		return fmt.Sprintf("kural %q yüklenmedi: %s", i.ID, i.Reason)
	}
	return fmt.Sprintf("kural #%d yüklenmedi: %s", i.Index+1, i.Reason)
}

// RuleFile is what ParseRules read: the rules that hold and the ones refused.
type RuleFile struct {
	Rules   []Rule
	Invalid []RuleIssue
	// Unknown lists the top-level fields this build does not know, sorted. They
	// are ignored with a warning: dropping the file for one would drop the
	// user's deny rules with it.
	Unknown []string
}

// ParseRules reads a rules file. A file that is not valid JSON in the expected
// shape, has another version or no "rules" array is an error and none of its
// rules apply; a rule that does not hold is listed in Invalid and the others
// load; an unknown top-level field is listed in Unknown and the rules load.
func ParseRules(data []byte) (RuleFile, error) {
	return parseRules(data, ruleIDSet(builtinRules))
}

func parseRules(data []byte, reserved map[string]bool) (RuleFile, error) {
	var top map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&top); err != nil {
		return RuleFile{}, fmt.Errorf("JSON ayrıştırılamadı: %v", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return RuleFile{}, errors.New("JSON ayrıştırılamadı: belgeden sonra fazladan veri")
	}
	var version *int
	if raw, ok := top["version"]; ok {
		var v int
		if json.Unmarshal(raw, &v) == nil {
			version = &v
		}
	}
	if version == nil || *version != rulesFileVersion {
		return RuleFile{}, fmt.Errorf("bilinmeyen sürüm (beklenen \"version\": %d)", rulesFileVersion)
	}
	var rules []json.RawMessage
	if raw, ok := top["rules"]; ok {
		if err := json.Unmarshal(raw, &rules); err != nil {
			return RuleFile{}, fmt.Errorf(`"rules" dizisi okunamadı: %v`, err)
		}
	}
	if rules == nil {
		return RuleFile{}, errors.New(`"rules" dizisi yok`)
	}
	var unknown []string
	for name := range top {
		if name != "version" && name != "rules" {
			unknown = append(unknown, name)
		}
	}
	sort.Strings(unknown)
	taken := make(map[string]bool, len(reserved))
	for id := range reserved {
		taken[id] = true
	}
	out := RuleFile{Unknown: unknown}
	for i, raw := range rules {
		var r Rule
		rd := json.NewDecoder(bytes.NewReader(raw))
		rd.DisallowUnknownFields()
		if err := rd.Decode(&r); err != nil {
			id := looseRuleID(raw)
			reason := "biçim: " + err.Error()
			if id != "" && taken[id] {
				reason = duplicateIDReason
			}
			if id != "" {
				taken[id] = true // an invalid rule still holds its id
			}
			out.Invalid = append(out.Invalid, RuleIssue{Index: i, ID: id, Reason: reason})
			continue
		}
		if r, issue, ok := checkRule(i, r, taken); ok {
			out.Rules = append(out.Rules, r)
		} else {
			out.Invalid = append(out.Invalid, issue)
		}
	}
	return out, nil
}

// looseRuleID names a rule that could not be decoded, when its id can still
// be read.
func looseRuleID(raw json.RawMessage) string {
	var named struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &named) != nil || !ruleIDPattern.MatchString(named.ID) {
		return ""
	}
	return named.ID
}

// validateRules checks a table of rules as the loader would and returns the
// ones that do not hold.
func validateRules(rules []Rule, reserved map[string]bool) []RuleIssue {
	_, issues := checkRules(rules, reserved)
	return issues
}

func checkRules(rules []Rule, reserved map[string]bool) ([]Rule, []RuleIssue) {
	taken := make(map[string]bool, len(reserved))
	for id := range reserved {
		taken[id] = true
	}
	var valid []Rule
	var issues []RuleIssue
	for i, r := range rules {
		if r, issue, ok := checkRule(i, r, taken); ok {
			valid = append(valid, r)
		} else {
			issues = append(issues, issue)
		}
	}
	return valid, issues
}

const duplicateIDReason = "aynı kimlikli başka bir kural var"

// checkRule validates one rule (canonicalizing its tool name) and records its
// id in taken. The id is taken whether or not the rule holds: a later rule
// with the same id is refused even when the first one was invalid.
func checkRule(i int, r Rule, taken map[string]bool) (Rule, RuleIssue, bool) {
	if r.ID != "" && taken[r.ID] {
		return r, RuleIssue{Index: i, ID: r.ID, Reason: duplicateIDReason}, false
	}
	if r.ID != "" {
		taken[r.ID] = true
	}
	if err := validateRule(&r); err != nil {
		return r, RuleIssue{Index: i, ID: r.ID, Reason: err.Error()}, false
	}
	return r, RuleIssue{}, true
}

func ruleIDSet(rules []Rule) map[string]bool {
	out := make(map[string]bool, len(rules))
	for _, r := range rules {
		out[r.ID] = true
	}
	return out
}

var ruleIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)

// validateRule checks the rule's shape, then runs its examples through the
// gate's own evaluation.
func validateRule(r *Rule) error {
	if !ruleIDPattern.MatchString(r.ID) {
		return errors.New(`"id" zorunlu: harf ya da rakamla başlayan, en çok 64 karakter [A-Za-z0-9._:-]`)
	}
	if strings.HasPrefix(r.ID, protectedRulePrefix) {
		return fmt.Errorf(`%q öneki korunan yollara ayrılmış`, protectedRulePrefix)
	}
	if strings.TrimSpace(r.Tool) == "" || strings.ContainsAny(r.Tool, " \t\r\n") {
		return errors.New(`"tool" zorunlu ve boşluk içeremez`)
	}
	r.Tool = tools.CanonicalToolName(r.Tool)
	switch r.Decision {
	case RuleAllow, RuleAsk, RuleDeny:
	default:
		return fmt.Errorf(`bilinmeyen "decision" %q (allow, ask ya da deny)`, r.Decision)
	}
	if r.Decision != RuleAllow && strings.TrimSpace(r.Reason) == "" {
		return fmt.Errorf(`%s kuralı "reason" ister`, r.Decision)
	}
	if r.Tool != tools.ToolBash {
		if r.Prefix != nil {
			return errors.New(`"prefix" yalnız Bash kurallarında olur`)
		}
		if r.Match != nil || r.NotMatch != nil {
			return errors.New(`örnekler ("match", "not_match") yalnız Bash kurallarında olur`)
		}
		// Without a path pattern an allow rule would cover every call of the
		// tool, wider than any standing permission's signature (Write:docs/*
		// does not cover private/secret.txt). It comes with path patterns.
		if r.Decision == RuleAllow {
			return errors.New("Bash dışı araçlarda allow henüz desteklenmiyor; yol desenleri gelince")
		}
		return nil
	}
	if len(r.Prefix) == 0 {
		return errors.New(`Bash kuralı en az bir sözcüklük "prefix" ister`)
	}
	for _, w := range r.Prefix {
		if w == "" || strings.Contains(w, dynamicWord) {
			return errors.New(`"prefix" boş sözcük içeremez`)
		}
	}
	if len(r.Match) == 0 {
		return errors.New(`Bash kuralı en az bir "match" örneği ister`)
	}
	for _, m := range r.Match {
		if !r.matchesCommand(m) {
			if r.Decision == RuleAllow {
				if plan := planBash(m, "", ""); plan.once {
					return fmt.Errorf("etkisiz allow kuralı: match örneği %q kalıcı izne açık değil (%s), allow onu geçiremez", m, plan.why)
				}
			}
			return fmt.Errorf("match örneği %q kuralla eşleşmiyor", m)
		}
	}
	for _, m := range r.NotMatch {
		if r.matchesCommand(m) {
			return fmt.Errorf("not_match örneği %q kuralla eşleşiyor", m)
		}
	}
	return nil
}

// matchesCommand is the gate's own reading of command for this Bash rule:
// deny and ask match when any command the parser sees matches (ruleView);
// allow matches when the call could carry a standing permission and every
// command in it matches (the path Gate.permittedBy takes with this rule as
// the only grant).
func (r *Rule) matchesCommand(command string) bool {
	if r.Decision != RuleAllow {
		argvs, _ := ruleCommands(command)
		for _, argv := range argvs {
			if r.matchesArgv(argv) {
				return true
			}
		}
		return false
	}
	plan := planBash(command, "", "")
	if plan.once || len(plan.argvs) == 0 {
		return false
	}
	for _, argv := range plan.argvs {
		if argv == nil || !r.matchesArgv(argv) {
			return false
		}
	}
	return true
}

// matchesArgv reports whether argv starts with the rule's prefix, read the
// way the H5.1b signature reads it (ruleWords).
func (r *Rule) matchesArgv(argv []string) bool {
	words := ruleWords(argv)
	if len(words) < len(r.Prefix) {
		return false
	}
	for i, p := range r.Prefix {
		if words[i] != p {
			return false
		}
	}
	return true
}

// ruleWords is argv as a rule prefix reads it: the program, then everything
// from the subcommand on, so the global options the signature skips (git
// --no-pager, npm --silent, git -C d) do not stand between them. A program
// without an option table is read as it is.
func ruleWords(argv []string) []string {
	if len(argv) < 2 {
		return argv
	}
	if scan := scanOptions(argv); scan.sub > 1 {
		return append([]string{argv[0]}, argv[scan.sub:]...)
	}
	return argv
}

// ---- the lenient view deny and ask look at ----

// dynamicWord stands for a word whose value is only known when the command
// runs ($x, $(…), a glob): it equals no prefix word, so such a word never
// matches and never stops a match after it.
const dynamicWord = "\x00"

// ruleCommands is every command the parser sees in command, as argv: the
// commands of chains, pipelines, subshells, groups, control structures and
// substitutions, what wrappers run (sudo, env, nice, timeout, xargs, find
// -exec…), and the commands of scripts run by bash -c, eval and the like or
// read by a shell from a here-string or a plain here-document (stdinScripts) -
// the same scope the blocklist uses (unwrapStep). ok is false when command
// cannot be analyzed; then deny and ask cannot be evaluated.
func ruleCommands(command string) ([][]string, bool) {
	var v ruleView
	ok := v.collect(command, 0)
	return v.argvs, ok
}

type ruleView struct{ argvs [][]string }

func (v *ruleView) collect(command string, depth int) bool {
	script, err := shellparse.Parse(command)
	if err != nil {
		return false
	}
	var scripts []string
	for _, c := range script.Commands {
		if c.Kind != shellparse.KindSimple || len(c.Words) == 0 {
			continue
		}
		words := make([]string, len(c.Words))
		for i, w := range c.Words {
			words[i] = dynamicWord
			if w.Literal() {
				words[i] = w.Value
			}
		}
		v.argvs = append(v.argvs, words)
		scripts = append(scripts, v.unwrap(words, 0)...)
		scripts = append(scripts, stdinScripts(script, c, words)...)
	}
	if depth < maxUnwrap {
		for _, s := range scripts {
			if !strings.Contains(s, dynamicWord) {
				v.collect(s, depth+1)
			}
		}
	}
	return true
}

// unwrap adds what a wrapper runs and returns the scripts commands run.
func (v *ruleView) unwrap(words []string, depth int) []string {
	if depth > maxUnwrap {
		return nil
	}
	words = dropLeadingAssignments(words)
	if len(words) == 0 {
		return nil
	}
	inners, scripts := unwrapStep(words)
	for _, inner := range inners {
		if len(inner) == 0 {
			continue
		}
		v.argvs = append(v.argvs, inner)
		scripts = append(scripts, v.unwrap(inner, depth+1)...)
	}
	return scripts
}

// ---- the loaded rules ----

// ruleSnapshot is one load of the rules: immutable, shared by every call
// until the file changes.
type ruleSnapshot struct {
	stamp    fileStamp
	rules    []Rule
	warnings []string
}

var builtin = sync.OnceValue(func() *ruleSnapshot {
	valid, issues := checkRules(builtinRules, nil)
	s := &ruleSnapshot{rules: valid}
	for _, i := range issues {
		s.warnings = append(s.warnings, "yerleşik "+i.String())
	}
	return s
})

// ruleCall is one call as deny and ask rules see it: the tool by its call
// name, and for Bash every command of the lenient view (parsed only when a
// Bash deny or ask rule is loaded).
type ruleCall struct {
	tool  string
	argvs [][]string
}

func (s *ruleSnapshot) view(call tools.Call, req Request) ruleCall {
	c := ruleCall{tool: tools.CanonicalToolName(call.Name)}
	if c.tool != tools.ToolBash || req.External {
		return c
	}
	for i := range s.rules {
		if r := &s.rules[i]; r.Decision != RuleAllow && r.Tool == tools.ToolBash {
			c.argvs, _ = ruleCommands(bashCommand(req))
			break
		}
	}
	return c
}

func (c ruleCall) denyOrAskMatches(r *Rule) bool {
	if r.Decision == RuleAllow || r.Tool != c.tool {
		return false
	}
	if r.Tool != tools.ToolBash {
		return true
	}
	for _, argv := range c.argvs {
		if r.matchesArgv(argv) {
			return true
		}
	}
	return false
}

// strictest is the rule that decides a call before the flow without rules:
// the first deny that matches, else the first ask, else nil.
func (s *ruleSnapshot) strictest(c ruleCall) *Rule {
	var ask *Rule
	for i := range s.rules {
		r := &s.rules[i]
		if !c.denyOrAskMatches(r) {
			continue
		}
		if r.Decision == RuleDeny {
			return r
		}
		if ask == nil {
			ask = r
		}
	}
	return ask
}

// allowFor returns the first allow rule covering one command of a Bash call.
// Allow rules exist for Bash only (validateRule).
func (s *ruleSnapshot) allowFor(tool string, argv []string) string {
	if tool != tools.ToolBash || argv == nil {
		return ""
	}
	for i := range s.rules {
		r := &s.rules[i]
		if r.Decision == RuleAllow && r.Tool == tool && r.matchesArgv(argv) {
			return r.ID
		}
	}
	return ""
}

// matched lists every rule that matches call, in table order: deny and ask
// through the lenient view, allow where it covers a command of a call that
// could carry a standing permission. For perms check.
func (s *ruleSnapshot) matched(c ruleCall, req Request, plan *bashPlan) []string {
	var out []string
	for i := range s.rules {
		r := &s.rules[i]
		switch {
		case r.Decision != RuleAllow:
			if c.denyOrAskMatches(r) {
				out = append(out, r.ID)
			}
		case r.Tool != tools.CanonicalToolName(req.Tool):
		case plan != nil && !plan.once:
			for _, argv := range plan.argvs {
				if argv != nil && r.matchesArgv(argv) {
					out = append(out, r.ID)
					break
				}
			}
		}
	}
	return out
}

// RuleSet is the rule file a gateway or CLI runs with, plus the built-in
// table. The file is checked on every use with a stat and reloaded when its
// modification time or size changed, so an edit applies to the next call
// without a restart; reading the snapshot itself takes no lock.
type RuleSet struct {
	path string
	logf func(format string, args ...any)

	mu   sync.Mutex // serializes reloads
	snap atomic.Pointer[ruleSnapshot]
}

// NewRuleSet loads the rules at path (a missing file is no rules) and logs
// what it could not load. logf may be nil. A warning names the rule and the
// reason, never the path, and is logged once per load rather than per call.
func NewRuleSet(path string, logf func(format string, args ...any)) *RuleSet {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	rs := &RuleSet{path: path, logf: logf}
	rs.current()
	return rs
}

// Rules returns a copy of the rules in force: the built-in table, then the
// file's. Nothing in it is shared with the snapshot calls are checked against.
func (rs *RuleSet) Rules() []Rule {
	src := rs.current().rules
	if len(src) == 0 {
		return nil
	}
	out := make([]Rule, len(src))
	for i, r := range src {
		r.Prefix = cloneStrings(r.Prefix)
		r.Match = cloneStrings(r.Match)
		r.NotMatch = cloneStrings(r.NotMatch)
		out[i] = r
	}
	return out
}

// cloneStrings copies s, keeping nil as nil (the JSON shape depends on it).
func cloneStrings(s []string) []string {
	if s == nil {
		return nil
	}
	return append(make([]string, 0, len(s)), s...)
}

// Warnings returns what the current load could not use.
func (rs *RuleSet) Warnings() []string {
	return append([]string(nil), rs.current().warnings...)
}

// fileStamp is what decides whether the file changed: its type and
// permission bits (a file made readable by chmod alone is read again), size
// and modification time. A rewrite keeping all of them is not seen.
type fileStamp struct {
	state   int8 // 0 missing, 1 present, 2 unreadable
	mode    fs.FileMode
	modTime int64
	size    int64
}

func (rs *RuleSet) stat() fileStamp {
	info, err := os.Stat(rs.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fileStamp{}
	case err != nil:
		return fileStamp{state: 2}
	}
	return fileStamp{state: 1, mode: info.Mode(), modTime: info.ModTime().UnixNano(), size: info.Size()}
}

var (
	errRulesNotRegular = errors.New("normal dosya değil")
	errRulesTooLarge   = fmt.Errorf("%d bayttan büyük", maxRulesFileSize)
)

// readRulesFile reads the rules file at path, refusing before any read what
// is not a regular file (a FIFO, device or socket can block the read or never
// end; a symlink to a regular file is fine) or is over the size limit. The
// file is opened without blocking and checked again once open, in case it
// was swapped in between, and at most the limit is read.
func readRulesFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if err := checkRulesFileInfo(info); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err = f.Stat(); err != nil {
		return nil, err
	}
	if err := checkRulesFileInfo(info); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxRulesFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxRulesFileSize {
		return nil, errRulesTooLarge
	}
	return data, nil
}

func checkRulesFileInfo(info fs.FileInfo) error {
	if !info.Mode().IsRegular() {
		return errRulesNotRegular
	}
	if info.Size() > maxRulesFileSize {
		return errRulesTooLarge
	}
	return nil
}

func (rs *RuleSet) current() *ruleSnapshot {
	stamp := rs.stat()
	if s := rs.snap.Load(); s != nil && s.stamp == stamp {
		return s
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	stamp = rs.stat()
	if s := rs.snap.Load(); s != nil && s.stamp == stamp {
		return s
	}
	s := rs.load(stamp)
	rs.snap.Store(s)
	for _, w := range s.warnings {
		rs.logf("izin kuralları: %s", w)
	}
	return s
}

func (rs *RuleSet) load(stamp fileStamp) *ruleSnapshot {
	base := builtin()
	s := &ruleSnapshot{stamp: stamp, rules: base.rules, warnings: base.warnings}
	ignored := func(why string) *ruleSnapshot {
		s.warnings = append(append([]string(nil), s.warnings...), "kural dosyası yok sayıldı: "+why)
		return s
	}
	switch {
	case stamp.state == 0:
		return s
	case stamp.state == 2:
		return ignored("okunamadı")
	}
	data, err := readRulesFile(rs.path)
	switch {
	case errors.Is(err, errRulesNotRegular), errors.Is(err, errRulesTooLarge):
		return ignored(err.Error())
	case err != nil:
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err // the path stays out of the log
		}
		return ignored("okunamadı: " + err.Error())
	}
	file, err := parseRules(data, ruleIDSet(base.rules))
	if err != nil {
		return ignored(err.Error())
	}
	s.rules = append(append([]Rule(nil), base.rules...), file.Rules...)
	s.warnings = append([]string(nil), s.warnings...)
	for _, name := range file.Unknown {
		s.warnings = append(s.warnings, UnknownFieldWarning(name))
	}
	for _, issue := range file.Invalid {
		s.warnings = append(s.warnings, issue.String())
	}
	return s
}

// UnknownFieldWarning is the warning for a top-level field of the rules file
// this build does not know. The name is quoted and cut short: it is file
// content that ends up in logs.
func UnknownFieldWarning(name string) string {
	if r := []rune(name); len(r) > 64 {
		name = string(r[:64]) + "…"
	}
	return fmt.Sprintf("kural dosyasında bilinmeyen üst düzey alan %q yok sayıldı, kurallar yüklendi", name)
}

// ReadRuleFile reads and checks the rules file at path without a gate, for
// `amadeus perms validate`.
func ReadRuleFile(path string) (RuleFile, error) {
	data, err := readRulesFile(path)
	if errors.Is(err, errRulesNotRegular) || errors.Is(err, errRulesTooLarge) {
		return RuleFile{}, fmt.Errorf("kural dosyası %v", err)
	}
	if err != nil {
		return RuleFile{}, err
	}
	return ParseRules(data)
}
