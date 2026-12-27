package approval

import (
	"strings"
	"unicode"

	"amadeus/internal/harness/shellparse"
	"amadeus/internal/harness/tools"
)

// CallTier is the tier of one call of t (H5.1d): tools.TierOf, narrowed to
// read for a call of the shell tool (tools.ShellTool, not a tool merely named
// Bash) whose command is read-only (ReadOnlyBash) and that does not run in
// the background. root is the session root. why says, for a shell call that
// is not read, which part kept it out ("" otherwise).
func CallTier(t tools.Tool, call tools.Call, root string) (tools.Tier, string) {
	tier := tools.TierOf(t)
	in, ok := tools.ShellCallInput(t, call.Input)
	if !ok {
		return tier, ""
	}
	if in.Background {
		return tier, "arka planda çalıştırma (run_in_background)"
	}
	if read, why := ReadOnlyBash(in.Command, in.Workdir, root); !read {
		return tier, why
	}
	return tools.TierRead, ""
}

// ReadOnlyBash reports whether command, run in dir (Bash's workdir argument)
// under the session root root, only reads (H5.1d), and when it does not, a
// short reason for the model. True only when all of these hold:
//
//   - root is known, and the command is not blocklisted;
//   - the command is a chain of simple commands joined by && || ; or |, with
//     no redirection but the four H5.1b leaves to every command (2>&1,
//     >/dev/null, 2>/dev/null, &>/dev/null), no assignment, substitution,
//     variable, unquoted glob, brace or leading tilde, no escape, no newline
//     (readOnlyChain). Quoted text is literal data and may hold any printable
//     character, so `find . -name '*.go'` and `git diff HEAD~1` qualify;
//   - every command is on the fixed read-only list (readOnlyPrograms) with
//     its own limits: wrappers, shells and interpreters are simply not on it;
//   - H5.1b's planner, run over the same commands, finds nothing once-only
//     (a cd that leaves the write scope, a workdir outside it, find -exec,
//     rg --pre and the rest of its tables);
//   - auto_risky would not ask about it (RiskyIn).
//
// Anything that cannot be analysed is not read-only. The list is code, not
// configuration: a person widens what passes with an allow rule, never this.
func ReadOnlyBash(command, dir, root string) (bool, string) {
	if root == "" {
		return false, "çalışma dizini bilinmiyor"
	}
	if strings.TrimSpace(command) == "" {
		return false, "boş komut"
	}
	if reason, blocked := Blocked(command); blocked {
		return false, "kara listede: " + reason
	}
	commands, why := readOnlyChain(command)
	if why != "" {
		return false, why
	}
	p := &bashPlanner{root: root}
	p.state, p.scoped = bashStart(root, dir)
	if !p.scoped {
		return false, "çalışma dizini kapsam dışında"
	}
	cd, git := false, false
	for _, c := range commands {
		if why := readOnlyCommand(c.words); why != "" {
			return false, why
		}
		switch c.words[0] {
		case "cd":
			cd = true
		case "git":
			git = true
		}
		p.run(c.words, 0, c.pipeline)
		if p.plan.once {
			return false, p.plan.why
		}
	}
	if cd && git {
		// git in another directory runs that repository's hooks and
		// configuration (core.fsmonitor and the like).
		return false, "cd ile git aynı komutta"
	}
	if RiskyIn(command, root, dir) {
		return false, "riskli komut (auto_risky sorar)"
	}
	return true, ""
}

// readOnlyChain is simpleChain with literal quoted text allowed (see
// ReadOnlyBash); the reason names what kept the command out.
func readOnlyChain(command string) ([]chainCommand, string) {
	for _, r := range command {
		if r == '\n' || r == '\r' {
			return nil, "satır sonu"
		}
		if unicode.IsControl(r) && r != '\t' || (unicode.IsSpace(r) && r != ' ' && r != '\t') {
			return nil, "denetim karakteri"
		}
	}
	script, err := shellparse.Parse(command)
	if err != nil {
		return nil, "analiz edilemeyen komut"
	}
	if len(script.Comments) > 0 {
		return nil, "yorum"
	}
	for _, f := range script.Frames {
		switch f.Kind {
		case shellparse.FrameCmdSubst, shellparse.FrameBackquote, shellparse.FrameProcSubst:
			return nil, "komut ikamesi"
		case shellparse.FrameSubshell, shellparse.FrameGroup:
			return nil, "alt kabuk ya da grup"
		default:
			return nil, "denetim yapısı (" + string(f.Kind) + ")"
		}
	}
	for _, c := range script.Commands {
		for _, r := range c.Redirects {
			if !harmlessRedirect(r) {
				return nil, "yönlendirme"
			}
		}
	}
	if len(script.Segments) == 0 || len(script.Commands) != len(script.Segments) {
		return nil, "analiz edilemeyen komut"
	}
	last := len(script.Segments) - 1
	out := make([]chainCommand, 0, len(script.Segments))
	for i, seg := range script.Segments {
		switch seg.Sep {
		case shellparse.SepNone:
			if i != last {
				return nil, "analiz edilemeyen komut"
			}
		case shellparse.SepSemicolon, shellparse.SepAnd, shellparse.SepOr, shellparse.SepPipe:
			if i == last {
				return nil, "sonda ayırıcı"
			}
		case shellparse.SepBackground:
			return nil, "arka plan (&)"
		default:
			return nil, "ayırıcı " + string(seg.Sep)
		}
		if seg.Command < 0 || seg.Negated {
			return nil, "analiz edilemeyen komut"
		}
		c := script.Commands[seg.Command]
		switch {
		case c.Kind != shellparse.KindSimple:
			return nil, "denetim yapısı (" + string(c.Kind) + ")"
		case len(c.Assigns) > 0:
			return nil, "değişken ataması"
		case c.Background:
			return nil, "arka plan (&)"
		case c.Negated || c.PipeAll || len(c.Words) == 0:
			return nil, "analiz edilemeyen komut"
		}
		words := make([]string, len(c.Words))
		for j, w := range c.Words {
			if why := readOnlyWord(w, j == 0); why != "" {
				return nil, why
			}
			words[j] = w.Value
		}
		out = append(out, chainCommand{words: words, pipeline: c.Pipeline})
	}
	return out, ""
}

// readOnlyWord accepts a word whose value is exactly its text: no expansion
// of any kind, no escape (a backslash in plain or double-quoted text), an
// unquoted ~ only inside a revision (HEAD~1, after a letter, digit, ^ or ~),
// any printable character inside quotes.
func readOnlyWord(w shellparse.Word, first bool) string {
	if w.Dynamic != 0 {
		return "genişleme (değişken, glob, küme ya da ~): " + w.Raw
	}
	var value []rune
	for _, p := range w.Parts {
		switch p.Kind {
		case shellparse.PartLit:
			for _, r := range p.Value {
				switch {
				case r == '~':
					if n := len(value); n == 0 || !(unicode.IsLetter(value[n-1]) || unicode.IsDigit(value[n-1]) || value[n-1] == '^' || value[n-1] == '~') {
						return "~ genişlemesi: " + w.Raw
					}
				case r == '^' || isSimpleTokenRune(r):
				case r == '\\':
					return "kaçış: " + w.Raw
				default:
					return "kabuk karakteri: " + w.Raw
				}
				value = append(value, r)
			}
		case shellparse.PartSingleQuoted:
			for _, r := range p.Value {
				if !unicode.IsPrint(r) {
					return "basılamayan karakter"
				}
				value = append(value, r)
			}
		case shellparse.PartDoubleQuoted:
			for _, inner := range p.Parts {
				if inner.Kind != shellparse.PartLit {
					return "genişleme: " + w.Raw
				}
				for _, r := range inner.Value {
					if r == '\\' {
						return "kaçış: " + w.Raw
					}
					if !unicode.IsPrint(r) {
						return "basılamayan karakter"
					}
					value = append(value, r)
				}
			}
		default:
			return "genişleme: " + w.Raw
		}
	}
	if string(value) != w.Value {
		return "analiz edilemeyen sözcük: " + w.Raw
	}
	if len(value) == 0 {
		return "boş sözcük"
	}
	if first && strings.ContainsRune(w.Value, '=') {
		return "değişken ataması"
	}
	return ""
}

// readOnlyCommand checks one command's words against the read-only list.
func readOnlyCommand(args []string) string {
	check, ok := readOnlyPrograms[args[0]]
	if !ok {
		return "liste dışı komut: " + args[0]
	}
	for _, a := range args[1:] {
		value := a
		if i := strings.IndexByte(a, '='); i >= 0 && strings.HasPrefix(a, "-") {
			value = a[i+1:]
		}
		if tools.SecretPath(value, false) {
			return "gizli dosya yolu: " + a
		}
	}
	if why := forbiddenOption(args); why != "" {
		return why
	}
	if why := check(args); why != "" {
		return why
	}
	return ""
}

// readOnlyArgv reports whether one command only reads by the read-only list:
// readOnlyCommand without its secret path check (H5.1e makes that one at the
// gate, protectedHits). A word of a command that does not is a write there.
func readOnlyArgv(args []string) bool {
	if len(args) == 0 {
		return false
	}
	check, ok := readOnlyPrograms[args[0]]
	return ok && forbiddenOption(args) == "" && check(args) == ""
}

// forbiddenOption is the general check of readOnlyForbidden: a word before --
// that is a short cluster holding a forbidden letter, or a long option whose
// name is a prefix of a forbidden one (an abbreviation, ambiguous or not) or
// starts with one.
func forbiddenOption(args []string) string {
	rule, ok := readOnlyForbidden[args[0]]
	if !ok {
		return ""
	}
	for _, a := range args[1:] {
		if a == "--" {
			return ""
		}
		if name, ok := strings.CutPrefix(a, "--"); ok {
			name, _, _ = strings.Cut(name, "=")
			if name == "" {
				continue
			}
			for _, l := range rule.long {
				if strings.HasPrefix(l, name) || strings.HasPrefix(name, l) {
					return args[0] + " --" + l + ": yazar, program çalıştırır ya da bitmez (" + a + ")"
				}
			}
			continue
		}
		if rule.short != "" && len(a) > 1 && a[0] == '-' && strings.ContainsAny(a[1:], rule.short) {
			return args[0] + " " + a + ": yazar, program çalıştırır ya da bitmez"
		}
	}
	return ""
}

// readOnlyPrograms is the fixed read-only list (H5.1d): program name to a
// check of its arguments, "" when the call only reads. Programs whose every
// option only reads take any argument except a short forbidden list; git must
// name an allowed subcommand. go is not on it at all: with GOTOOLCHAIN=auto
// any go command may download a toolchain. A name with a / never matches.
var readOnlyPrograms = map[string]func(args []string) string{
	"ls": anyArgs, "pwd": anyArgs, "cat": anyArgs, "head": anyArgs, "tail": tailReadOnly,
	"wc": anyArgs, "nl": anyArgs, "stat": anyArgs, "du": anyArgs, "df": anyArgs,
	"basename": anyArgs, "dirname": anyArgs, "realpath": anyArgs, "readlink": anyArgs,
	"which": anyArgs, "type": anyArgs, "whoami": anyArgs, "id": anyArgs, "uname": anyArgs,
	// [ is not here: the parser reads a lone [ as a glob and auto_risky asks
	// about it; test is the same program.
	"echo": anyArgs, "printf": anyArgs, "true": anyArgs, "false": anyArgs, "test": anyArgs,
	"cmp": anyArgs, "diff": anyArgs, "comm": anyArgs, "cut": anyArgs, "tr": anyArgs, "column": anyArgs,
	"grep": anyArgs, "egrep": anyArgs, "fgrep": anyArgs,
	// Their forbidden options are in readOnlyForbidden.
	"rg": anyArgs, "file": anyArgs, "tree": anyArgs, "sort": anyArgs,
	"jq":   jqReadOnly,
	"uniq": uniqReadOnly,
	"date": dateReadOnly,
	"find": findReadOnly,
	"sed":  sedReadOnly,
	"git":  gitReadOnly,
	// The planner (bashPlanner.changeDirectory) keeps cd inside the session's
	// write scope; anything else about it is once-only there.
	"cd": anyArgs,
}

func anyArgs([]string) string { return "" }

// forbiddenOptions are the options of one program on the read-only list that
// write a file, run a program, reach the network or never end.
type forbiddenOptions struct {
	// short letters are refused anywhere in a short cluster (-uo is -u -o).
	short string
	// long names are refused written out, with =value, abbreviated (any
	// prefix: GNU getopt and git take an unambiguous one, and an ambiguous
	// one is refused too) and extended (any name that starts with one).
	long []string
	// words are refused by the program's own check (find -exec, git -c);
	// listed so the table test demands a row for each.
	words []string
}

// readOnlyForbidden is every program's forbidden options (fix 1): the
// general check (forbiddenOption) applies short and long to every word before
// --, ahead of the program's own check.
var readOnlyForbidden = map[string]forbiddenOptions{
	// --pre and -z run programs (--pre is once-only already, H5.1b; kept here
	// so the list stands alone); --hostname-bin runs its program for
	// hyperlinks.
	"rg":   {short: "z", long: []string{"pre", "search-zip", "hostname-bin"}},
	"file": {short: "Cz", long: []string{"compile", "uncompress"}},
	"tree": {short: "oR", long: []string{"output"}},
	// -T: temporary files in that directory.
	"sort": {short: "oT", long: []string{"output", "compress-program", "temporary-directory"}},
	// following never ends (a +Nf operand too, tailReadOnly).
	"tail": {short: "fF", long: []string{"follow", "retry"}},
	// jq clusters short options: -rf is -r -f.
	"jq":   {short: "fL", long: []string{"from-file", "library-path"}},
	"date": {long: []string{"set"}, words: []string{"-s"}},
	"sed":  {long: []string{"in-place", "file"}, words: []string{"-i", "-f"}},
	"find": {words: []string{"-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprint0", "-fprintf", "-fls"}},
	// after the subcommand: write a file (--output), run a program
	// (--ext-diff, --textconv and --filters through configured drivers, grep
	// --open-files-in-pager, the exec options) or change git's program path.
	"git": {
		long:  []string{"output", "ext-diff", "textconv", "filters", "open-files-in-pager", "exec-path", "upload-pack", "receive-pack", "exec"},
		words: []string{"-c", "-O", "-p", "--paginate", "--batch", "--batch-check", "--batch-command", "--follow-symlinks"},
	},
}

// tail's obsolete +N[bcl][f] operand (BSD tail reads it, f follows); -f,
// -F, --follow and --retry are in readOnlyForbidden.
func tailReadOnly(args []string) string {
	for _, a := range args[1:] {
		if a == "--" {
			return ""
		}
		if strings.HasPrefix(a, "+") && strings.ContainsAny(a, "fF") {
			return "tail " + a + ": izler, bitmez"
		}
	}
	return ""
}

// jq reads; its env builtin and $ENV print the environment, which may hold
// tokens, so a program naming them is refused, and so is a program or module
// from a file (-f, -L), which this check cannot see.
func jqReadOnly(args []string) string {
	for _, a := range args[1:] {
		if strings.Contains(a, "env") || strings.Contains(a, "ENV") {
			return "jq: ortam değişkenlerini okur (env)"
		}
		if a == "-f" || a == "-L" || strings.HasPrefix(a, "--from-file") || strings.HasPrefix(a, "--library-path") ||
			(strings.HasPrefix(a, "-L") && !strings.HasPrefix(a, "--")) {
			return "jq: program ya da modül dosyadan (" + a + ")"
		}
	}
	return ""
}

// uniq's second operand is an output file.
func uniqReadOnly(args []string) string {
	operands := 0
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			operands += len(args) - i - 1
			i = len(args)
		case a == "-f" || a == "-s" || a == "-w":
			i++
		case a != "-" && strings.HasPrefix(a, "-"):
		default:
			operands++
		}
	}
	if operands > 1 {
		return "uniq: ikinci argüman çıktı dosyasıdır"
	}
	return ""
}

// date with -s/--set, or with an operand that is not a +format, sets the
// clock.
func dateReadOnly(args []string) string {
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-d" || a == "-f" || a == "-r" || a == "-v" || a == "-z" || a == "--date" || a == "--file" || a == "--reference":
			i++
		case strings.HasPrefix(a, "--"):
			if name, _, _ := strings.Cut(a[2:], "="); name != "" && strings.HasPrefix("set", name) {
				return "date --set saati değiştirir"
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			if strings.Contains(a[1:], "s") {
				return "date -s saati değiştirir"
			}
		case !strings.HasPrefix(a, "+"):
			return "date: + ile başlamayan argüman saati değiştirir"
		}
	}
	return ""
}

// find's actions that run, delete or write. -exec and the rest are once-only
// already (H5.1b); kept here so the list stands alone.
func findReadOnly(args []string) string {
	for _, a := range args[1:] {
		switch a {
		case "-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprint0", "-fprintf", "-fls":
			return "find " + a + ": komut çalıştırır, siler ya da dosya yazar"
		}
	}
	return ""
}

// sed only with -n (prints only what it is told to), never -i or a script
// file, and every script read by sedScriptReadOnly.
func sedReadOnly(args []string) string {
	quiet := false
	var scripts []string
	explicit := false
	operands := false
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case operands || a == "-" || !strings.HasPrefix(a, "-"):
			if !explicit {
				scripts, explicit = append(scripts, a), true
			}
		case a == "--":
			operands = true
		case a == "-n" || a == "--quiet" || a == "--silent":
			quiet = true
		case a == "-e" || a == "--expression":
			if i+1 >= len(args) {
				return "sed: -e betiksiz"
			}
			scripts, explicit = append(scripts, args[i+1]), true
			i++
		case strings.HasPrefix(a, "--expression="):
			scripts, explicit = append(scripts, strings.TrimPrefix(a, "--expression=")), true
		case strings.HasPrefix(a, "--in-place") || strings.HasPrefix(a, "-i"):
			return "sed -i dosyayı yerinde değiştirir"
		case a == "-E" || a == "-r" || a == "-s" || a == "-z" || a == "-u" ||
			a == "--regexp-extended" || a == "--separate" || a == "--null-data" || a == "--unbuffered" || a == "--posix":
		case strings.HasPrefix(a, "--"):
			return "sed: tanınmayan seçenek " + a
		default:
			// a cluster of short options: -nE; e last takes the next word
			for k, c := range a[1:] {
				switch c {
				case 'n':
					quiet = true
				case 'E', 'r', 's', 'z', 'u':
				case 'e':
					if k != len(a)-2 || i+1 >= len(args) {
						return "sed: " + a + " çözümlenemedi"
					}
					scripts, explicit = append(scripts, args[i+1]), true
					i++
				case 'i':
					return "sed -i dosyayı yerinde değiştirir"
				default:
					return "sed: -" + string(c) + " salt okunur listede değil"
				}
			}
		}
	}
	if !quiet {
		return "sed yalnız -n ile salt okunur sayılır"
	}
	if len(scripts) == 0 {
		return "sed: betik yok"
	}
	for _, s := range scripts {
		if !sedScriptReadOnly(s) {
			return "sed betiği yazar, çalıştırır ya da okunamadı (w, e, r, a/i/c)"
		}
	}
	return ""
}

// sedScriptReadOnly reads a sed script and accepts only commands that print
// or move through the input: p P = l n N d D q Q g G h H x z { } b t T :, s
// with the flags g p i I m M and a number, and y. w, W, r, R, e, a, i, c, v,
// F and anything it cannot follow are refused.
func sedScriptReadOnly(s string) bool {
	i := 0
	skipBlank := func() {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == ';') {
			i++
		}
	}
	delimited := func(delim byte) bool {
		for i < len(s) {
			switch s[i] {
			case '\\':
				i += 2
				continue
			case delim:
				i++
				return true
			}
			i++
		}
		return false
	}
	address := func() bool {
		for {
			switch {
			case i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '$' || s[i] == '~' || s[i] == '+'):
				i++
			case i < len(s) && s[i] == '/':
				i++
				if !delimited('/') {
					return false
				}
				for i < len(s) && (s[i] == 'I' || s[i] == 'M') {
					i++
				}
			case i < len(s) && (s[i] == ',' || s[i] == '!' || s[i] == ' '):
				i++
			default:
				return true
			}
		}
	}
	for {
		skipBlank()
		if i >= len(s) {
			return true
		}
		if !address() || i >= len(s) {
			return false
		}
		c := s[i]
		i++
		switch c {
		case '{', '}', '=', 'd', 'D', 'g', 'G', 'h', 'H', 'l', 'n', 'N', 'p', 'P', 'x', 'z', 'q', 'Q':
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
		case 'b', 't', 'T', ':':
			for i < len(s) && s[i] != ';' {
				i++
			}
		case 's', 'y':
			if i >= len(s) {
				return false
			}
			d := s[i]
			i++
			if d == '\\' || d == '\n' || !delimited(d) || !delimited(d) {
				return false
			}
			if c == 'y' {
				continue
			}
			for i < len(s) && s[i] != ';' && s[i] != '}' {
				switch f := s[i]; {
				case f == 'g' || f == 'p' || f == 'i' || f == 'I' || f == 'm' || f == 'M' || f == ' ' || f >= '0' && f <= '9':
					i++
				default:
					return false
				}
			}
		default:
			return false
		}
	}
}

// gitReadOnlySubcommands are the git subcommands that only read; branch,
// remote, tag and stash only in their listing forms (gitReadOnly).
var gitReadOnlySubcommands = map[string]bool{
	"status": true, "log": true, "diff": true, "show": true, "branch": true, "rev-parse": true,
	"ls-files": true, "blame": true, "describe": true, "remote": true, "tag": true, "stash": true,
	"shortlog": true, "cat-file": true, "grep": true,
}

// gitReadOnly: no global option but --no-pager (-p/--paginate, -c, -C and
// the rest are refused), a subcommand of gitReadOnlySubcommands, no -c or -O
// after it (grep's -O in a cluster too: -nOcat is -n -O cat); the long options
// that write or run are readOnlyForbidden's.
func gitReadOnly(args []string) string {
	i := 1
	if i < len(args) && args[i] == "--no-pager" {
		i++
	}
	if i >= len(args) {
		return "git: alt komut yok"
	}
	if strings.HasPrefix(args[i], "-") {
		return "git " + args[i] + ": genel seçenek salt okunur listede değil"
	}
	sub, rest := args[i], args[i+1:]
	if !gitReadOnlySubcommands[sub] {
		return "git " + sub + ": salt okunur listede değil"
	}
	for _, a := range rest {
		if a == "--" {
			break
		}
		short := len(a) > 1 && a[0] == '-' && a[1] != '-'
		if a == "-c" || (short && a[1] == 'O') || (sub == "grep" && short && strings.ContainsRune(a, 'O')) {
			return "git " + sub + " " + a + ": program ya da yapılandırma"
		}
	}
	listing := func(flags ...string) bool {
		for _, a := range rest {
			for _, f := range flags {
				if a == f {
					return true
				}
			}
		}
		return false
	}
	switch sub {
	case "branch":
		list := listing("--list")
		for _, a := range rest {
			switch a {
			case "-a", "-r", "-v", "-vv", "--all", "--remotes", "--verbose", "--list", "--show-current", "--no-color":
			default:
				if strings.HasPrefix(a, "-") || !list {
					return "git branch: yalnız listeleme (-a, -r, -v, --list) salt okunur"
				}
			}
		}
	case "remote":
		for _, a := range rest {
			if a != "-v" && a != "--verbose" {
				return "git remote: yalnız argümansız ya da -v salt okunur"
			}
		}
	case "tag":
		list := listing("-l", "--list")
		for _, a := range rest {
			if a != "-l" && a != "--list" && (strings.HasPrefix(a, "-") || !list) {
				return "git tag: yalnız argümansız ya da -l salt okunur"
			}
		}
	case "stash":
		if len(rest) == 0 || rest[0] != "list" {
			return "git stash: yalnız stash list salt okunur"
		}
	case "cat-file":
		// --batch-command reads commands from its input (remote-object-info
		// reaches a remote); --batch*, --textconv, --filters and the rest
		// are out with every other form.
		if len(rest) != 2 || (rest[0] != "-t" && rest[0] != "-s" && rest[0] != "-p" && rest[0] != "-e") || strings.HasPrefix(rest[1], "-") {
			return "git cat-file: yalnız -t, -s, -p ya da -e ile tek nesne salt okunur"
		}
	}
	return ""
}
