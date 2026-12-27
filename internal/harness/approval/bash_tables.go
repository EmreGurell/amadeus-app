package approval

import (
	"regexp"
	"strings"
)

// The tables below decide how a Bash command's argv maps to the permission it
// needs (H5.1b). They are data on purpose: every row carries the reason it is
// there, and bash_tables_test.go holds a matching and a non-matching example
// for each. They are accident prevention, not a security boundary: a script
// file, a Makefile or an interpreter running a file can still do anything
// (see the H5.1b report's list of known ways around them).

// maxUnwrap bounds how many wrappers and `-c` scripts are opened, one inside
// the other. Past it the command is once-only.
const maxUnwrap = 8

// ---- transparent wrappers (decision 3) ----

// wrapperRule is a program that runs the rest of its argv as a command and
// changes nothing that matters for a permission. inner returns the index of
// the wrapped command's name in args (args[0] is the wrapper itself), len(args)
// when no command follows (the wrapper is then the command), or -1 with a
// reason when the wrapper's own options make the call once-only.
type wrapperRule struct {
	name  string
	why   string
	inner func(args []string) (int, string)
}

var wrapperRules = []wrapperRule{
	{"env", "yalnız VAR=x atamalarıyla; -i/-u/-S/-C/--chdir ortamı ya da dizini değiştirir, -S kendi başına bir komut satırı ayrıştırır", envInner},
	{"command", "işlev ve takma adları atlayıp programı çalıştırır; -v/-V yalnız sorgu, -p PATH'i değiştirir", commandInner},
	{"builtin", "yerleşik komutu çalıştırır; seçeneği yok", plainInner},
	{"nice", "yalnız önceliği değiştirir (-n N, -N, --adjustment=N)", niceInner},
	{"nohup", "yalnız SIGHUP'ı yok sayar", plainInner},
	{"time", "yalnız süreyi ölçer; -p dışındaki seçenekler (GNU -o dosya) yazabilir", timeInner},
	{"timeout", "yalnız süre sınırı koyar (bilinen bayraklar ve geçerli bir süre)", timeoutInner},
	{"stdbuf", "yalnız akış tamponlamasını değiştirir (-i/-o/-e MOD)", stdbufInner},
	{"busybox", "ilk argüman çalışacak applet'tir (busybox rm = rm); seçenek (--list, --install) ya da düz olmayan applet adı tek seferlik", appletInner},
	{"toybox", "busybox ile aynı", appletInner},
}

// appletName is a plain applet name: no path, no blank, no option.
var appletName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]*$`)

func appletInner(args []string) (int, string) {
	if len(args) < 2 || !appletName.MatchString(args[1]) {
		return -1, args[0] + ": applet yok ya da düz bir ad değil"
	}
	return 1, ""
}

func wrapperFor(name string) *wrapperRule {
	for i := range wrapperRules {
		if wrapperRules[i].name == name {
			return &wrapperRules[i]
		}
	}
	return nil
}

func plainInner(args []string) (int, string) {
	i := 1
	if i < len(args) && args[i] == "--" {
		i++
	}
	if i < len(args) && strings.HasPrefix(args[i], "-") {
		return -1, args[0] + " seçeneği"
	}
	return i, ""
}

func envInner(args []string) (int, string) {
	for i := 1; i < len(args); i++ {
		a := args[i]
		if name, value, ok := envAssignment(a); ok {
			if why := steeringVariable(name, value); why != "" {
				return -1, why
			}
			continue
		}
		if strings.HasPrefix(a, "-") {
			return -1, "env seçeneği " + a
		}
		return i, ""
	}
	return len(args), ""
}

func commandInner(args []string) (int, string) {
	if len(args) > 1 && (args[1] == "-v" || args[1] == "-V") {
		return len(args), "" // a query: the signature is `command`
	}
	return plainInner(args)
}

var integerWord = regexp.MustCompile(`^[+-]?[0-9]+$`)

func niceInner(args []string) (int, string) {
	i := 1
	for i < len(args) {
		a := args[i]
		switch {
		case a == "-n" || a == "--adjustment":
			if i+1 >= len(args) || !integerWord.MatchString(args[i+1]) {
				return -1, "nice önceliği"
			}
			i += 2
		case strings.HasPrefix(a, "--adjustment="):
			if !integerWord.MatchString(strings.TrimPrefix(a, "--adjustment=")) {
				return -1, "nice önceliği"
			}
			i++
		case strings.HasPrefix(a, "-n") && integerWord.MatchString(a[2:]):
			i++
		case strings.HasPrefix(a, "-") && integerWord.MatchString(a):
			i++
		case a == "--":
			return i + 1, ""
		case strings.HasPrefix(a, "-"):
			return -1, "nice seçeneği " + a
		default:
			return i, ""
		}
	}
	return i, ""
}

func timeInner(args []string) (int, string) {
	i := 1
	for i < len(args) && args[i] == "-p" {
		i++
	}
	if i < len(args) && strings.HasPrefix(args[i], "-") {
		return -1, "time seçeneği " + args[i]
	}
	return i, ""
}

var durationWord = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?[smhd]?$`)

func timeoutInner(args []string) (int, string) {
	i := 1
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		a := args[i]
		switch {
		case a == "-s" || a == "--signal" || a == "-k" || a == "--kill-after":
			if i+1 >= len(args) {
				return -1, "timeout seçeneği"
			}
			i += 2
		case strings.HasPrefix(a, "--signal=") || strings.HasPrefix(a, "--kill-after="),
			a == "--preserve-status" || a == "--foreground" || a == "-v" || a == "--verbose":
			i++
		case a == "--":
			i++
			goto duration
		default:
			return -1, "timeout seçeneği " + a
		}
	}
duration:
	if i >= len(args) || !durationWord.MatchString(args[i]) {
		return -1, "timeout süresi"
	}
	if i+1 >= len(args) {
		return -1, "timeout komutsuz"
	}
	return i + 1, ""
}

func stdbufInner(args []string) (int, string) {
	i := 1
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		a := args[i]
		switch {
		case a == "-i" || a == "-o" || a == "-e":
			if i+1 >= len(args) {
				return -1, "stdbuf seçeneği"
			}
			i += 2
		case len(a) > 2 && (a[:2] == "-i" || a[:2] == "-o" || a[:2] == "-e"),
			strings.HasPrefix(a, "--input=") || strings.HasPrefix(a, "--output=") || strings.HasPrefix(a, "--error="):
			i++
		case a == "--":
			return i + 1, ""
		default:
			return -1, "stdbuf seçeneği " + a
		}
	}
	return i, ""
}

// ---- privilege (decision 3) ----

// privilegeRule is a program that runs a command as another user. Always
// once-only; the signature carries the inner command behind the program's
// name (`sudo rm`), so a grant for `rm` never covers `sudo rm`.
type privilegeRule struct {
	name string
	why  string
}

var privilegeRules = []privilegeRule{
	{"sudo", "komutu başka kullanıcı (root) olarak çalıştırır"},
	{"doas", "sudo'nun OpenBSD karşılığı"},
	{"su", "başka kullanıcı olarak kabuk ya da -c komutu çalıştırır"},
}

func isPrivilege(name string) bool {
	for _, r := range privilegeRules {
		if r.name == name {
			return true
		}
	}
	return false
}

// sudoValueOptions take a value as the next word.
var sudoValueOptions = map[string]bool{
	"-u": true, "-g": true, "-C": true, "-D": true, "-h": true, "-p": true, "-r": true, "-t": true, "-U": true, "-T": true,
	"--user": true, "--group": true, "--close-from": true, "--chdir": true, "--host": true, "--prompt": true,
	"--role": true, "--type": true, "--other-user": true, "--command-timeout": true,
}

// privilegeInner is where the command a sudo/doas call runs starts, or -1
// when it runs a shell or nothing (sudo -s, sudo -i, su).
func privilegeInner(args []string) int {
	if args[0] == "su" {
		return -1
	}
	i := 1
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		a := args[i]
		switch {
		case a == "--":
			i++
			return orNone(i, args)
		case sudoValueOptions[a]:
			i += 2
		case strings.Contains(a, "=") || (len(a) == 2 && !strings.ContainsAny(a[1:], "siekKlvV")):
			i++
		default:
			return -1
		}
	}
	return orNone(i, args)
}

func orNone(i int, args []string) int {
	if i >= len(args) {
		return -1
	}
	return i
}

// ---- shells (decision 4) ----

// reparsedShells are the shells whose `-c '<script>'` is read again with the
// same (bash) parser. fish, csh, tcsh and the other shells below have another
// syntax (or none we read): their -c is once-only like any other shell call.
var reparsedShells = map[string]bool{"bash": true, "sh": true, "zsh": true, "ksh": true, "dash": true, "ash": true}

var otherShells = map[string]bool{
	"fish": true, "csh": true, "tcsh": true, "mksh": true,
	"hush": true, "rbash": true, "rksh": true, "pwsh": true, "powershell": true, "elvish": true,
	"nu": true, "xonsh": true, "yash": true, "oksh": true, "posh": true,
}

func isShell(name string) bool { return reparsedShells[name] || otherShells[name] }

// ---- re-interpreters (decision 4) ----

// reinterpretRule is a program (or a use of one) that runs code the argv does
// not name as a command: another command line, a script from stdin or text,
// a program option. A match makes the call once-only, and auto_risky asks.
type reinterpretRule struct {
	name    string
	why     string
	matches func(args []string) bool
}

var reinterpretRules = []reinterpretRule{
	{"eval", "argümanlarını kabuk komutu olarak çalıştırır", always("eval")},
	{"exec", "kabuğun yerine başka program koyar; ardından gelen her şey o programın", always("exec")},
	{"source", "dosyayı bu kabukta betik olarak çalıştırır", always("source")},
	{".", "source ile aynı", always(".")},
	{"xargs", "stdin'den okuduğu argümanlarla komut çalıştırır; argümanlar imzada görünmez", always("xargs")},
	{"watch", "argümanlarını sh -c ile tekrar tekrar çalıştırır", always("watch")},
	{"parallel", "argümanlarından komut satırları kurar", always("parallel")},
	{"ssh", "uzak makinede komut ya da kabuk; -o ProxyCommand/LocalCommand yerelde komut çalıştırır", always("ssh")},
	{"runner", "argv'deki komutu çalıştıran yardımcılar (setsid, flock, chroot, unshare, nsenter, ionice, chrt, taskset, caffeinate, arch, script, sg, xcrun)", isRunner},
	{"find", "-exec/-execdir/-ok/-okdir komut çalıştırır; -delete siler; -fprint*/-fls dosya yazar", findExecutes},
	{"rg", "--pre her dosya için verilen programı çalıştırır", rgPre},
	{"interpreter", "python/node/perl/ruby/php/osascript: betik yolu (ya da python -m modül) dışında her biçim: kod bayrağı, değer alan ya da bilinmeyen seçenek, stdin'den betik", interpreterCode},
	{"awk", "programda system( ya da | (komuta boru); program dosyadan ya da dinamikse bilinmez", awkExecutes},
	{"sed", "e komutu ve s///e bayrağı kabuk komutu çalıştırır; -f ile betik dosyadan gelir", sedExecutes},
	{"tar", "--to-command, --checkpoint-action, -I/--use-compress-program, -F/--info-script, --rsh-command program çalıştırır", tarExecutes},
	{"git exec", "--upload-pack/--receive-pack/--exec ve clone -u karşı tarafta çalışacak programı verir", gitExecOption},
	{"container", "docker/podman run|exec ve kubectl exec|run|debug kapsayıcıda komut çalıştırır", containerExec},
}

// reinterpreterName reports whether some reinterpretRules row is about the
// program name (whatever its arguments).
func reinterpreterName(name string) bool {
	switch name {
	case "eval", "exec", "source", ".", "xargs", "watch", "parallel", "ssh", "find", "rg", "sed", "gsed",
		"node", "nodejs", "perl", "ruby", "php", "osascript", "docker", "podman", "kubectl":
		return true
	}
	return runners[name] || awkNames[name] || tarNames[name] || name == "python" ||
		strings.HasPrefix(name, "python2") || strings.HasPrefix(name, "python3")
}

func always(name string) func([]string) bool {
	return func(args []string) bool { return args[0] == name }
}

var runners = map[string]bool{
	"setsid": true, "flock": true, "chroot": true, "unshare": true, "nsenter": true,
	"ionice": true, "chrt": true, "taskset": true, "caffeinate": true,
	"arch": true, "script": true, "sg": true, "xcrun": true,
}

func isRunner(args []string) bool { return runners[args[0]] }

func reinterprets(args []string) (string, bool) {
	for _, r := range reinterpretRules {
		if r.matches(args) {
			return r.name, true
		}
	}
	return "", false
}

func findExecutes(args []string) bool {
	if args[0] != "find" {
		return false
	}
	for _, a := range args[1:] {
		switch a {
		case "-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprint0", "-fprintf", "-fls":
			return true
		}
	}
	return false
}

func rgPre(args []string) bool {
	if args[0] != "rg" {
		return false
	}
	for _, a := range args[1:] {
		if a == "--pre" || strings.HasPrefix(a, "--pre=") {
			return true
		}
	}
	return false
}

// interpreterFlags are, per interpreter, the only options a standing
// permission may see before the script path: flags that take no value and
// load or run nothing (fix 1 of H5.1b: the rule is a short list of what is
// harmless, not a list of code options, since an option taking a value
// (-W x, -I dir, -d ini) hid the code option after it). php -f takes the
// script path as its value.
var interpreterFlags = map[string]map[string]bool{
	"python":    setOf("-u", "-B", "-q", "-s", "-E", "-I", "-O", "-OO", "-v", "-V", "--version"),
	"node":      setOf("--version", "-v"),
	"perl":      setOf("-w", "-v"),
	"ruby":      setOf("-w", "-v", "--version"),
	"php":       setOf("-l", "-v", "--version", "-f"),
	"osascript": setOf(),
}

func setOf(words ...string) map[string]bool {
	out := map[string]bool{}
	for _, w := range words {
		out[w] = true
	}
	return out
}

// pythonModule is a plain module name for python -m.
var pythonModule = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)*$`)

func interpreterKind(name string) string {
	switch {
	case name == "python" || strings.HasPrefix(name, "python3") || strings.HasPrefix(name, "python2"):
		return "python"
	case name == "node" || name == "nodejs":
		return "node"
	case name == "perl" || name == "ruby" || name == "php" || name == "osascript":
		return name
	}
	return ""
}

// interpreterCode reports whether an interpreter call is anything other than
// running a script file: the words after the program must be harmless flags
// (interpreterFlags) and then the script path, or (python) harmless flags and
// -m with a plain module name. Any other option, known or not, a code option
// wherever it stands, a script from stdin (no script, `-`) or a non-literal
// module counts as running code the argv does not name.
func interpreterCode(args []string) bool {
	kind := interpreterKind(args[0])
	if kind == "" {
		return false
	}
	flags := interpreterFlags[kind]
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case kind == "python" && a == "-m":
			return i+1 >= len(args) || !pythonModule.MatchString(args[i+1])
		case kind == "php" && a == "-f":
			return i+1 >= len(args) || strings.HasPrefix(args[i+1], "-")
		case !strings.HasPrefix(a, "-"):
			return false // the script file: what it does is not seen here
		case !flags[a]:
			return true
		}
	}
	return true // no script: read from stdin
}

var awkNames = map[string]bool{"awk": true, "gawk": true, "mawk": true, "nawk": true}

func awkExecutes(args []string) bool {
	if !awkNames[args[0]] {
		return false
	}
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return awkProgramRuns(args, i+1)
		case a == "-f" || strings.HasPrefix(a, "-f") || strings.HasPrefix(a, "--file") || a == "-E" || strings.HasPrefix(a, "--exec"):
			return true
		case a == "-F" || a == "-v":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return awkProgramRuns(args, i)
		}
	}
	return true // no program text
}

func awkProgramRuns(args []string, i int) bool {
	if i >= len(args) || strings.Contains(args[i], shellExpansion) {
		return true
	}
	return strings.Contains(args[i], "system") || strings.Contains(args[i], "|")
}

func sedExecutes(args []string) bool {
	if args[0] != "sed" && args[0] != "gsed" {
		return false
	}
	var scripts []string
	explicit := false
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-e" || a == "--expression":
			if i+1 >= len(args) {
				return true
			}
			scripts, explicit = append(scripts, args[i+1]), true
			i++
		case strings.HasPrefix(a, "--expression="):
			scripts, explicit = append(scripts, strings.TrimPrefix(a, "--expression=")), true
		case a == "-f" || strings.HasPrefix(a, "--file") || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a[1:], "f")):
			return true
		case a == "-l" || a == "--line-length":
			i++
		case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.HasSuffix(a, "e") && !strings.HasPrefix(a, "-i"):
			// a cluster ending in e (-ne) takes the next word as script
			if i+1 >= len(args) {
				return true
			}
			scripts, explicit = append(scripts, args[i+1]), true
			i++
		case strings.HasPrefix(a, "-"):
		default:
			if !explicit {
				scripts, explicit = append(scripts, a), true
			}
		}
	}
	if len(scripts) == 0 {
		return true
	}
	for _, s := range scripts {
		if strings.Contains(s, shellExpansion) || sedScriptExecutes(s) {
			return true
		}
	}
	return false
}

// sedScriptExecutes reads a sed script just far enough to find an `e`
// command or an `e` flag on `s`. Anything it cannot follow counts as
// executing.
func sedScriptExecutes(s string) bool {
	i := 0
	skipBlank := func() {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == ';' || s[i] == '\n') {
			i++
		}
	}
	// delimited reads a regex or replacement up to the unescaped delim.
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
				continue
			case i < len(s) && s[i] == '/':
				i++
				if !delimited('/') {
					return false
				}
				for i < len(s) && (s[i] == 'I' || s[i] == 'M') {
					i++
				}
				continue
			case i+1 < len(s) && s[i] == '\\':
				d := s[i+1]
				i += 2
				if !delimited(d) {
					return false
				}
				continue
			case i < len(s) && (s[i] == ',' || s[i] == '!' || s[i] == ' '):
				i++
				continue
			}
			return true
		}
	}
	for {
		skipBlank()
		if i >= len(s) {
			return false
		}
		if !address() {
			return true
		}
		if i >= len(s) {
			return false
		}
		c := s[i]
		i++
		switch c {
		case 'e':
			return true
		case '{', '}', '=', 'd', 'D', 'g', 'G', 'h', 'H', 'l', 'n', 'N', 'p', 'P', 'x', 'z', 'F', 'q', 'Q':
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
		case 'b', 't', 'T', ':', 'r', 'R', 'w', 'W', 'a', 'i', 'c', 'v', 'L':
			// the rest of the line is the argument
			for i < len(s) && s[i] != '\n' && !(c != 'a' && c != 'i' && c != 'c' && s[i] == ';') {
				i++
			}
		case 's', 'y':
			if i >= len(s) {
				return true
			}
			d := s[i]
			i++
			if !delimited(d) || !delimited(d) {
				return true
			}
			if c == 'y' {
				continue
			}
			for i < len(s) && s[i] != ';' && s[i] != '\n' && s[i] != '}' {
				switch s[i] {
				case 'e':
					return true
				case 'w':
					// w file: the rest of the line is the file name
					for i < len(s) && s[i] != '\n' {
						i++
					}
					continue
				}
				i++
			}
		default:
			return true
		}
	}
}

var tarNames = map[string]bool{"tar": true, "gtar": true, "bsdtar": true}

func tarExecutes(args []string) bool {
	if !tarNames[args[0]] {
		return false
	}
	for i, a := range args[1:] {
		switch {
		case strings.HasPrefix(a, "--"):
			for _, p := range []string{"--to-command", "--checkpoint-action", "--use-compress-program", "--info-script", "--new-volume-script", "--rsh-command"} {
				if a == p || strings.HasPrefix(a, p+"=") {
					return true
				}
			}
		case strings.HasPrefix(a, "-"):
			if strings.ContainsAny(a[1:], "IF") {
				return true
			}
		case i == 0:
			// old-style key letters without a dash: tar xIf
			if strings.ContainsAny(a, "IF") {
				return true
			}
		}
	}
	return false
}

func gitExecOption(args []string) bool {
	if args[0] != "git" {
		return false
	}
	clone := false
	for _, a := range args[1:] {
		for _, p := range []string{"--upload-pack", "--receive-pack", "--exec"} {
			if a == p || strings.HasPrefix(a, p+"=") {
				return true
			}
		}
		if a == "clone" {
			clone = true
		}
		if clone && a == "-u" {
			return true
		}
	}
	return false
}

func containerExec(args []string) bool {
	var verbs map[string]bool
	switch args[0] {
	case "docker", "podman":
		verbs = map[string]bool{"run": true, "exec": true}
	case "kubectl":
		verbs = map[string]bool{"exec": true, "run": true, "debug": true}
	default:
		return false
	}
	for _, a := range args[1:] {
		if verbs[a] {
			return true
		}
	}
	return false
}

// ---- programs no standing permission covers (decision 5) ----

// noStandingRule is a program whose bare signature is too wide to grant:
// `Bash:rm` would cover every rm. Its calls are once-only, and a recorded
// grant for it is not applied.
type noStandingRule struct {
	name string
	why  string
}

var noStandingRules = []noStandingRule{
	{"rm", "her dosyayı silebilir; imza hedefi taşımaz"},
	{"rmdir", "rm ile aynı (boş dizin)"},
	{"dd", "aygıta ya da dosyaya ham yazar"},
	{"mkfs", "dosya sistemi biçimlendirir (mkfs.* dahil)"},
	{"chmod", "her dosyanın iznini değiştirebilir"},
	{"chown", "sahipliği değiştirir"},
	{"chgrp", "chown ile aynı (grup)"},
	{"kill", "her sürece sinyal gönderebilir"},
	{"pkill", "kill ile aynı (ada göre)"},
	{"killall", "kill ile aynı (ada göre)"},
	{"shutdown", "makineyi kapatır (kara liste de engeller)"},
	{"reboot", "shutdown ile aynı"},
	{"halt", "shutdown ile aynı"},
	{"poweroff", "shutdown ile aynı"},
	{"shred", "dosya içeriğini geri dönüşsüz ezer (-u ile siler)"},
	{"unlink", "rm ile aynı (tek dosya)"},
	{"truncate", "dosyanın içeriğini keser"},
	{"wipefs", "aygıttaki dosya sistemi imzalarını siler"},
	{"diskutil", "disk biçimlendirir, böler, siler (macOS)"},
}

func noStanding(name string) bool {
	for _, r := range noStandingRules {
		if r.name == name || (r.name == "mkfs" && strings.HasPrefix(name, "mkfs.")) {
			return true
		}
	}
	return false
}

// ---- global options (decisions 1 and 2) ----

// globalOption is one option of a program's option table.
//
//   - value: takes the next word as its value (or =value / attached).
//   - target: changes which directory, repository, registry or cluster the
//     command acts on, or injects configuration; the call is once-only.
//   - exec: injects configuration that can run a program (git -c
//     core.sshCommand, npm --userconfig script-shell); auto_risky asks too.
type globalOption struct {
	name   string
	value  bool
	target bool
	exec   bool
	why    string
}

// optionTable is one program's options.
//
//   - leading: the options sit between the program and its subcommand. An
//     option the table does not know makes the call once-only (its effect is
//     unknown), and the subcommand is the first word after the known ones.
//   - anywhere: target options are looked for in every word, not just before
//     the subcommand (make, npm, kubectl accept them anywhere).
type optionTable struct {
	program  string
	leading  bool
	anywhere bool
	options  []globalOption
}

var optionTables = []optionTable{
	{program: "git", leading: true, options: []globalOption{
		{name: "-C", value: true, target: true, why: "başka bir dizinde çalışır"},
		{name: "--git-dir", value: true, target: true, why: "başka bir depoyu kullanır"},
		{name: "--work-tree", value: true, target: true, why: "başka bir çalışma ağacını kullanır"},
		{name: "--namespace", value: true, target: true, why: "başka ref ad alanını kullanır"},
		{name: "-c", value: true, target: true, exec: true, why: "yapılandırma enjekte eder (core.sshCommand, alias.x=!..., core.pager)"},
		{name: "--config-env", value: true, target: true, exec: true, why: "-c ile aynı, değer ortamdan"},
		{name: "--exec-path", target: true, exec: true, why: "git alt programlarının aranacağı dizini değiştirir"},
		{name: "--no-pager", why: "yalnız sayfalayıcıyı kapatır"},
	}},
	{program: "gh", leading: true, anywhere: true, options: []globalOption{
		{name: "-R", value: true, target: true, why: "başka bir depoda çalışır"},
		{name: "--repo", value: true, target: true, why: "-R ile aynı"},
	}},
	{program: "npm", leading: true, anywhere: true, options: []globalOption{
		{name: "--prefix", value: true, target: true, why: "başka bir paket dizininde çalışır"},
		{name: "-C", value: true, target: true, why: "--prefix ile aynı"},
		{name: "--userconfig", value: true, target: true, exec: true, why: "başka .npmrc (script-shell vb.)"},
		{name: "--globalconfig", value: true, target: true, exec: true, why: "--userconfig ile aynı"},
		{name: "--registry", value: true, target: true, why: "paketleri başka kayıt defterinden alır/gönderir"},
		{name: "--workspace", value: true, target: true, why: "başka bir çalışma alanı paketinde çalışır"},
		{name: "-w", value: true, target: true, why: "--workspace ile aynı"},
		{name: "--workspaces", target: true, why: "tüm çalışma alanı paketlerinde çalışır"},
		{name: "--include-workspace-root", target: true, why: "çalışma alanı kökünü de hedefe katar"},
		{name: "--global", target: true, why: "proje yerine genel (global) kuruluma işler"},
		{name: "-g", target: true, why: "--global ile aynı"},
		{name: "--location", value: true, target: true, why: "--location=global genel kuruluma işler"},
		{name: "--silent", why: "yalnız çıktıyı kısar"},
	}},
	{program: "yarn", leading: true, anywhere: true, options: []globalOption{
		{name: "--cwd", value: true, target: true, why: "başka bir dizinde çalışır"},
		{name: "--silent", why: "yalnız çıktıyı kısar"},
	}},
	{program: "pnpm", leading: true, anywhere: true, options: []globalOption{
		{name: "-C", value: true, target: true, why: "başka bir dizinde çalışır"},
		{name: "--dir", value: true, target: true, why: "-C ile aynı"},
		{name: "-w", target: true, why: "çalışma alanı köküne geçer"},
		{name: "--workspace-root", target: true, why: "-w ile aynı"},
		{name: "--filter", value: true, target: true, why: "başka paket(ler)de çalışır"},
		{name: "-F", value: true, target: true, why: "--filter ile aynı"},
		{name: "--global", target: true, why: "proje yerine genel (global) kuruluma işler"},
		{name: "-g", target: true, why: "--global ile aynı"},
		{name: "--silent", why: "yalnız çıktıyı kısar"},
	}},
	{program: "brew", leading: true},
	{program: "terraform", leading: true, options: []globalOption{
		{name: "-chdir", value: true, target: true, why: "başka bir dizindeki yapılandırmayla çalışır (-chdir=x)"},
	}},
	{program: "go", options: []globalOption{
		{name: "-C", value: true, target: true, why: "başka bir dizinde çalışır"},
	}},
	{program: "make", anywhere: true, options: []globalOption{
		{name: "-C", value: true, target: true, why: "başka bir dizinde çalışır"},
		{name: "--directory", value: true, target: true, why: "-C ile aynı"},
		{name: "-f", value: true, target: true, why: "başka bir Makefile'ın tariflerini çalıştırır"},
		{name: "--file", value: true, target: true, why: "-f ile aynı"},
		{name: "--makefile", value: true, target: true, why: "-f ile aynı"},
		{name: "-E", value: true, target: true, why: "Makefile metni enjekte eder"},
		{name: "--eval", value: true, target: true, why: "-E ile aynı"},
		{name: "-I", value: true, target: true, why: "include edilecek Makefile dizinini değiştirir"},
		{name: "--include-dir", value: true, target: true, why: "-I ile aynı"},
	}},
	{program: "cargo", anywhere: true, options: []globalOption{
		{name: "-C", value: true, target: true, why: "başka bir dizinde çalışır"},
		{name: "--manifest-path", value: true, target: true, why: "başka bir paketi derler/çalıştırır"},
		{name: "--config", value: true, target: true, exec: true, why: "yapılandırma enjekte eder (target.runner vb.)"},
	}},
	{program: "docker", options: dockerTargets},
	{program: "podman", options: dockerTargets},
	{program: "kubectl", anywhere: true, options: []globalOption{
		{name: "--context", value: true, target: true, why: "başka kümeye bağlanır"},
		{name: "--kubeconfig", value: true, target: true, why: "başka yapılandırma"},
		{name: "--server", value: true, target: true, why: "başka API sunucusu"},
		{name: "-s", value: true, target: true, why: "--server ile aynı"},
		{name: "--cluster", value: true, target: true, why: "başka küme"},
		{name: "--user", value: true, target: true, why: "başka kimlik"},
		{name: "--token", value: true, target: true, why: "başka kimlik"},
		{name: "--as", value: true, target: true, why: "başka kimliğe bürünür"},
	}},
}

var dockerTargets = []globalOption{
	{name: "-H", value: true, target: true, why: "başka bir Docker sunucusuna bağlanır"},
	{name: "--host", value: true, target: true, why: "-H ile aynı"},
	{name: "--context", value: true, target: true, why: "başka bağlam (sunucu)"},
	{name: "-c", value: true, target: true, why: "--context ile aynı"},
	{name: "--config", value: true, target: true, why: "başka istemci yapılandırması"},
}

func optionTableFor(program string) *optionTable {
	for i := range optionTables {
		if optionTables[i].program == program {
			return &optionTables[i]
		}
	}
	return nil
}

// match finds word's option in the table: exact, -opt=value (terraform
// -chdir=x, --git-dir=x), a single-letter option with its value attached
// (-Cdir), or a long option abbreviated (below).
func (t *optionTable) match(word string) (globalOption, bool, bool) {
	for _, o := range t.options {
		switch {
		case word == o.name:
			return o, true, false
		case len(o.name) > 2 && strings.HasPrefix(word, o.name+"="):
			return o, true, true
		case len(o.name) == 2 && o.value && strings.HasPrefix(word, o.name) && !strings.HasPrefix(word, "--"):
			return o, true, true
		}
	}
	return t.abbreviated(word)
}

// abbreviated reads --pre (or --pre=x) as the target or exec long option it
// is a prefix of, at least two letters long: npm and other option parsers
// accept an unambiguous prefix. An ambiguous prefix counts as every option it
// fits (once-only; exec if one of them is). A skipped option has no
// abbreviation: an abbreviated one stays unknown.
func (t *optionTable) abbreviated(word string) (globalOption, bool, bool) {
	if !strings.HasPrefix(word, "--") {
		return globalOption{}, false, false
	}
	name, _, attached := strings.Cut(word, "=")
	if len(name) < 4 {
		return globalOption{}, false, false
	}
	var found []globalOption
	for _, o := range t.options {
		if (o.target || o.exec) && strings.HasPrefix(o.name, "--") && strings.HasPrefix(o.name, name) {
			found = append(found, o)
		}
	}
	switch len(found) {
	case 0:
		return globalOption{}, false, false
	case 1:
		return found[0], true, attached
	}
	o := globalOption{name: name, target: true, why: "belirsiz kısaltma"}
	for _, f := range found {
		o.value = o.value || f.value
		o.exec = o.exec || f.exec
		o.why += " " + f.name
	}
	return o, true, attached
}

// optionScan is what a program's option table says about one argv.
type optionScan struct {
	sub     int    // index of the subcommand word, -1 for none
	once    string // non-empty: why the call is once-only
	exec    bool   // an option injects configuration that can run a program
	unknown bool   // a leading option the table does not know
}

// scanOptions reads args (args[0] is the program) against its table. Without
// a table the subcommand is the second word, as before H5.1b.
func scanOptions(args []string) optionScan {
	t := optionTableFor(args[0])
	if t == nil {
		return optionScan{sub: legacySub(args)}
	}
	out := optionScan{sub: -1}
	i := 1
	for i < len(args) && strings.HasPrefix(args[i], "-") && args[i] != "-" {
		if args[i] == "--" {
			i++
			break
		}
		o, ok, attached := t.match(args[i])
		if !ok {
			if t.leading {
				out.unknown = true
				out.once = args[0] + " seçeneği " + args[i]
			}
			if !t.leading {
				break
			}
			i++
			continue
		}
		out.note(o, args[0])
		i++
		if o.value && !attached {
			i++
		}
	}
	if t.anywhere {
		for j := i; j < len(args); j++ {
			if o, ok, _ := t.match(args[j]); ok && o.target {
				out.note(o, args[0])
			}
		}
	}
	switch {
	case i < len(args) && isSubcommand(args[i]) && (t.leading || i > 1):
		// The first word after the known global options (decision 1). For a
		// table that is not leading, i > 1 only after a target option,
		// which is once-only: this changes the card label alone.
		out.sub = i
	case !t.leading:
		out.sub = legacySub(args)
	}
	// yarn's global target is a subcommand, not an option (yarn global add x).
	if args[0] == "yarn" && out.sub >= 0 && args[out.sub] == "global" && out.once == "" {
		out.once = "yarn global: genel (global) kuruluma işler"
	}
	return out
}

func (s *optionScan) note(o globalOption, program string) {
	if o.target && s.once == "" {
		s.once = program + " " + o.name + ": " + o.why
	}
	if o.exec {
		s.exec = true
	}
}

// legacySub is the signature rule before H5.1b: the second word when it looks
// like a verb.
func legacySub(args []string) int {
	if len(args) > 1 && isSubcommand(args[1]) {
		return 1
	}
	return -1
}

// ---- environment (decision 3) ----

// steeringVariables can change what program runs or what it loads: assigning
// one makes the call once-only (and auto_risky asks).
var steeringVariables = []struct {
	name   string
	prefix bool
	why    string
}{
	{name: "PATH", why: "hangi programın çalışacağını değiştirir"},
	{name: "LD_PRELOAD", why: "her programa kütüphane yükler"},
	{name: "LD_LIBRARY_PATH", why: "kütüphane arama yolunu değiştirir"},
	{name: "LD_AUDIT", why: "her programa denetim kütüphanesi yükler"},
	{name: "DYLD_", prefix: true, why: "macOS dinamik bağlayıcısı (DYLD_INSERT_LIBRARIES vb.)"},
	{name: "BASH_ENV", why: "etkileşimsiz bash'in her açılışta çalıştırdığı dosya"},
	{name: "ENV", why: "sh'nin açılışta çalıştırdığı dosya"},
	{name: "SHELLOPTS", why: "kabuk seçeneklerini değiştirir"},
	{name: "BASHOPTS", why: "kabuk seçeneklerini değiştirir"},
	{name: "IFS", why: "sözcük bölmeyi değiştirir"},
	{name: "PROMPT_COMMAND", why: "kabuk komut olarak çalıştırır"},
	{name: "PS4", why: "set -x ile genişletilir (komut ikamesi çalışır)"},
	{name: "CDPATH", why: "cd'nin hedefini değiştirir"},
	{name: "GIT_SSH", why: "git'in çalıştırdığı ssh programı"},
	{name: "GIT_SSH_COMMAND", why: "git'in çalıştırdığı ssh komutu"},
	{name: "GIT_EXEC_PATH", why: "git alt programlarının dizini"},
	{name: "GIT_CONFIG", prefix: true, why: "git yapılandırması enjekte eder (GIT_CONFIG_GLOBAL, _COUNT, _KEY_n, _PARAMETERS)"},
	{name: "GIT_DIR", why: "başka depo (--git-dir ile aynı)"},
	{name: "GIT_WORK_TREE", why: "başka çalışma ağacı"},
	{name: "GIT_ASKPASS", why: "git'in çalıştırdığı program"},
	{name: "SSH_ASKPASS", why: "ssh'nin çalıştırdığı program"},
	{name: "GIT_PROXY_COMMAND", why: "git'in çalıştırdığı program"},
	{name: "GIT_EXTERNAL_DIFF", why: "git'in çalıştırdığı program"},
	{name: "GIT_PAGER", why: "git'in çalıştırdığı program"},
	{name: "GIT_EDITOR", why: "git'in çalıştırdığı program"},
	{name: "GIT_SEQUENCE_EDITOR", why: "git'in çalıştırdığı program"},
	{name: "EDITOR", why: "araçların çalıştırdığı program"},
	{name: "VISUAL", why: "araçların çalıştırdığı program"},
	{name: "PAGER", why: "araçların çalıştırdığı program"},
	{name: "NODE_OPTIONS", why: "node'a --require vb. ekler"},
	{name: "NODE_PATH", why: "node modül arama yolu"},
	{name: "PYTHONPATH", why: "python modül arama yolu"},
	{name: "PYTHONSTARTUP", why: "python'un açılışta çalıştırdığı dosya"},
	{name: "PYTHONHOME", why: "python kurulum dizini"},
	{name: "RUBYOPT", why: "ruby'ye -r vb. ekler"},
	{name: "RUBYLIB", why: "ruby kütüphane yolu"},
	{name: "PERL5OPT", why: "perl'e -M vb. ekler"},
	{name: "PERL5LIB", why: "perl kütüphane yolu"},
	{name: "PERLLIB", why: "perl kütüphane yolu"},
	{name: "NPM_CONFIG_", prefix: true, why: "npm yapılandırması (script-shell vb.)"},
	{name: "npm_config_", prefix: true, why: "npm yapılandırması (script-shell vb.)"},
}

// steeringVariable returns why assigning name=value can steer execution, or
// "". GOFLAGS is ordinary except for -toolexec and -exec, which run a program.
func steeringVariable(name, value string) string {
	for _, v := range steeringVariables {
		if name == v.name || (v.prefix && strings.HasPrefix(name, v.name)) {
			return name + ": " + v.why
		}
	}
	if name == "GOFLAGS" && strings.Contains(value, "exec") {
		return "GOFLAGS: -toolexec/-exec bir program çalıştırır"
	}
	return ""
}

var assignmentWord = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)=(.*)$`)

func envAssignment(word string) (string, string, bool) {
	m := assignmentWord.FindStringSubmatch(word)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}
