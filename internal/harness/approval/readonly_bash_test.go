package approval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

// H5.1d acceptance 2: which Bash commands are read-only, the only Bash plan
// mode lets through. Nothing here runs a command: ReadOnlyBash only parses.
//
// why, on a row that is not read-only, is a piece of the reason the plan lock
// shows the model ("" checks only the verdict).
type readOnlyRow struct {
	command string
	dir     string
	want    bool
	why     string
}

var readOnlyBashRows = []readOnlyRow{
	// read-only
	{command: "ls", want: true},
	{command: "ls -la", want: true},
	{command: "ls -la src", want: true},
	{command: "pwd", want: true},
	{command: "cat a.txt", want: true},
	{command: "cat a | head -5", want: true},
	{command: "head -n 20 f", want: true},
	{command: "tail -5 f", want: true},
	{command: "wc -l f", want: true},
	{command: "nl f", want: true},
	{command: "stat f", want: true},
	{command: "file f", want: true},
	{command: "du -sh .", want: true},
	{command: "df -h", want: true},
	{command: "tree -L 2", want: true},
	{command: "basename a/b", want: true},
	{command: "dirname a/b", want: true},
	{command: "realpath sub", want: true},
	{command: "readlink -f sub", want: true},
	{command: "which go", want: true},
	{command: "type ls", want: true},
	{command: "whoami", want: true},
	{command: "id", want: true},
	{command: "uname -a", want: true},
	{command: "date", want: true},
	{command: "date +%Y-%m-%d", want: true},
	{command: "date -u '+%H:%M'", want: true},
	{command: "echo hi", want: true},
	{command: "printf '%s\\n' a", want: true},
	{command: "true", want: true},
	{command: "test -f a", want: true},
	{command: "[ -f a ]", why: "genişleme"},
	{command: "cmp a b", want: true},
	{command: "diff -u a b", want: true},
	{command: "comm a b", want: true},
	{command: "cut -d, -f1 f", want: true},
	{command: "cat f | tr a-z A-Z", want: true},
	{command: "sort f", want: true},
	{command: "sort -u f | uniq -c", want: true},
	{command: "uniq f", want: true},
	{command: "uniq -f 1 f", want: true},
	{command: "column -t f", want: true},
	{command: "jq .name f.json", want: true},
	{command: "jq '.a | keys' f.json", want: true},
	{command: "grep -rn foo src", want: true},
	{command: "egrep 'a|b' f", want: true},
	{command: "fgrep x f", want: true},
	{command: "rg foo src 2>/dev/null", want: true},
	{command: "rg -n --hidden 'func \\w+' src", want: true},
	{command: "find . -name '*.go'", want: true},
	{command: "find . -type f -newer a", want: true},
	{command: "sed -n 1,5p f", want: true},
	{command: "sed -n '/a/p' f", want: true},
	{command: "sed -n -e 1p -e '$p' f", want: true},
	{command: "sed -n 's/a/b/gp' f", want: true},
	{command: "git status", want: true},
	{command: "git status --short", want: true},
	{command: "git log --oneline | head", want: true},
	{command: "git log -p -3", want: true},
	{command: "git diff HEAD~1", want: true},
	{command: "git diff HEAD^ --stat", want: true},
	{command: "git show HEAD", want: true},
	{command: "git branch", want: true},
	{command: "git branch -a", want: true},
	{command: "git branch -v", want: true},
	{command: "git branch --list 'h5*'", want: true},
	{command: "git rev-parse HEAD", want: true},
	{command: "git ls-files", want: true},
	{command: "git blame f", want: true},
	{command: "git describe --tags", want: true},
	{command: "git remote", want: true},
	{command: "git remote -v", want: true},
	{command: "git tag", want: true},
	{command: "git tag -l 'v*'", want: true},
	{command: "git stash list", want: true},
	{command: "git shortlog -sn", want: true},
	{command: "git cat-file -p HEAD", want: true},
	{command: "git grep foo", want: true},
	{command: "git --no-pager log -1", want: true},
	{command: "false", want: true},
	{command: "tail -n +5 f", want: true},
	{command: "git cat-file -t HEAD", want: true},
	{command: "git cat-file -s HEAD", want: true},
	{command: "git cat-file -e HEAD:f", want: true},
	{command: "cd sub && ls", want: true},
	{command: "cd sub && cat a", want: true},
	{command: "ls >/dev/null 2>&1", want: true},
	{command: "git status 2>&1 | head -20", want: true},
	{command: "wc -l f && echo ok", want: true},
	{command: "ls || echo yok", want: true},
	{command: "ls; pwd", want: true},
	{command: "ls", dir: "sub", want: true},

	// not read-only
	{command: "ls > f", why: "yönlendirme"},
	{command: "ls >> f", why: "yönlendirme"},
	{command: "cat < f", why: "yönlendirme"},
	{command: "printf x > f", why: "yönlendirme"},
	{command: "cat <<EOF\nx\nEOF", why: "satır sonu"},
	{command: "git status && rm x", why: "rm"},
	{command: "cat f | tee g", why: "liste dışı komut: tee"},
	{command: "find . -delete", why: "find"},
	{command: "find . -name x -fprint out", why: "find"},
	{command: "find . -ok rm '{}' ';'", why: "find"},
	{command: "find . -okdir rm '{}' ';'", why: "find"},
	{command: "find . -exec cat '{}' ';'", why: "find"},
	{command: "find . -execdir cat '{}' ';'", why: "find"},
	{command: "find . -fprint0 out", why: "find"},
	{command: "find . -fprintf out x", why: "find"},
	{command: "find . -fls out", why: "find"},
	{command: "sed -i s/a/b/ f", why: "sed"},
	{command: "sed -n -i 1p f", why: "sed"},
	{command: "sed -ni 1p f", why: "sed"},
	{command: "sed -n --in-place 1p f", why: "sed"},
	{command: "sed -n 'w out' f", why: "sed"},
	{command: "sed -n '1w out' f", why: "sed"},
	{command: "sed -n 's/a/b/w out' f", why: "sed"},
	{command: "sed -n '1e ls' f", why: "sed"},
	{command: "sed 1,5p f", why: "sed"},
	{command: "sed -n -f script.sed f", why: "sed"},
	{command: "git branch -D x", why: "git branch"},
	{command: "git branch -d x", why: "git branch"},
	{command: "git branch -m a b", why: "git branch"},
	{command: "git branch newbranch", why: "git branch"},
	{command: "git tag -d v1", why: "git tag"},
	{command: "git tag v2", why: "git tag"},
	{command: "git tag -a v2 -m x", why: "git tag"},
	{command: "git remote add o url", why: "git remote"},
	{command: "git remote remove o", why: "git remote"},
	{command: "git remote set-url o u", why: "git remote"},
	{command: "git stash", why: "git stash"},
	{command: "git stash pop", why: "git stash"},
	{command: "git -C d status", why: "git"},
	{command: "git -c core.pager=x log", why: "git"},
	{command: "git --exec-path=/x status", why: "git"},
	{command: "git log --output=f", why: "--output"},
	{command: "git diff --ext-diff", why: "--ext-diff"},
	{command: "git grep -Ocat foo", why: "-O"},
	{command: "git grep --open-files-in-pager=cat foo", why: "--open-files-in-pager"},
	{command: "git commit -m x", why: "git commit"},
	{command: "git push", why: "git push"},
	{command: "git checkout x", why: "git checkout"},
	{command: "git fetch", why: "git fetch"},
	{command: "echo $(rm x)", why: "ikame"},
	{command: "echo `rm x`", why: "ikame"},
	{command: "echo $HOME", why: "genişleme"},
	{command: "bash -c ls", why: "liste dışı komut: bash"},
	{command: "sh -c 'ls'", why: "liste dışı komut: sh"},
	{command: "nice ls", why: "liste dışı komut: nice"},
	{command: "env X=1 ls", why: "liste dışı komut: env"},
	{command: "X=1 ls", why: "atama"},
	{command: "timeout 5 ls", why: "liste dışı komut: timeout"},
	{command: "make", why: "liste dışı komut: make"},
	{command: "make test", why: "liste dışı komut: make"},
	// go is not on the list at all: with GOTOOLCHAIN=auto any go command may
	// download a toolchain.
	{command: "go version", why: "liste dışı komut: go"},
	{command: "go env GOPATH", why: "liste dışı komut: go"},
	{command: "go env -json", why: "liste dışı komut: go"},
	{command: "go env -json GOPATH GOOS", why: "liste dışı komut: go"},
	{command: "go test ./...", why: "liste dışı komut: go"},
	{command: "go build ./...", why: "liste dışı komut: go"},
	{command: "go vet ./...", why: "liste dışı komut: go"},
	{command: "go list ./...", why: "liste dışı komut: go"},
	{command: "go run .", why: "liste dışı komut: go"},
	{command: "go env -w GOFLAGS=x", why: "liste dışı komut: go"},
	{command: "go env -u GOFLAGS", why: "liste dışı komut: go"},
	{command: "python3 x.py", why: "liste dışı komut: python3"},
	{command: "node a.js", why: "liste dışı komut: node"},
	{command: "awk '{print}' f", why: "liste dışı komut: awk"},
	{command: "sort -o f f", why: "sort"},
	{command: "sort -uo f f", why: "sort"},
	{command: "sort --output=f f", why: "sort"},
	{command: "sort --outp=f f", why: "sort"},
	{command: "sort --compress-program=gzip f", why: "sort"},
	{command: "tree -o out", why: "tree"},
	{command: "tree -R", why: "tree"},
	{command: "uniq a b", why: "uniq"},
	{command: "date -s 2020-01-01", why: "date"},
	{command: "date --set=2020-01-01", why: "date"},
	{command: "date 0101010170", why: "date"},
	{command: "file -C -m x", why: "file"},
	{command: "jq -n env", why: "jq"},
	{command: "jq -f prog.jq f.json", why: "jq"},
	{command: "jq -L lib '.a' f.json", why: "jq"},
	{command: "rg -z foo", why: "rg"},
	{command: "rg --search-zip foo", why: "rg"},
	{command: "file -z f.gz", why: "file"},
	{command: "cat ~/.ssh/id_rsa", why: "~"},
	{command: "cat /home/u/.ssh/id_rsa", why: "gizli"},
	{command: "grep -r key /home/u/.aws", why: "gizli"},
	{command: "ls; reboot", why: "kara liste"},
	{command: "ls 'unterminated", why: "analiz edilemeyen"},
	{command: "ls &", why: "arka plan"},
	{command: "(ls)", why: "alt kabuk"},
	{command: "{ ls; }", why: "alt kabuk"},
	{command: "if true; then ls; fi", why: "denetim"},
	{command: "ls\nrm x", why: "satır sonu"},
	{command: "ls # yorum", why: "yorum"},
	{command: "cd /", why: "cd"},
	{command: "cd / && ls", why: "cd"},
	{command: "cd /usr && ls", why: "cd"},
	{command: "cd", why: "cd"},
	{command: "cd sub && git status", why: "cd ile git"},
	{command: "rm -rf x", why: "rm"},
	{command: "touch f", why: "liste dışı komut: touch"},
	{command: "mkdir d", why: "liste dışı komut: mkdir"},
	{command: "cp a b", why: "liste dışı komut: cp"},
	{command: "mv a b", why: "liste dışı komut: mv"},
	{command: "ls *.go", why: "genişleme"},
	{command: "ls {a,b}", why: "genişleme"},
	{command: "xargs cat", why: "xargs"},
	{command: "curl http://example.com", why: "liste dışı komut: curl"},
	{command: "./script.sh", why: "liste dışı komut: ./script.sh"},
	{command: "/bin/ls", why: "liste dışı komut: /bin/ls"},
	{command: "rg --pre cat foo", why: "rg"},
	{command: "echo hi | sh", why: "liste dışı komut: sh"},
	{command: "cat f | bash", why: "liste dışı komut: bash"},
	{command: "ls \\-la", why: "kaçış"},
	{command: "echo \"a\\$b\"", why: "kaçış"},
	{command: "echo x=~/y", why: "~"},
	{command: "ls", dir: "/", why: "çalışma dizini"},
	{command: "", why: "boş"},

	// H5.1d fix 1 (review 1). Every row below read as read-only before.
	// sort writes temporary files into -T's directory.
	{command: "sort -T . f", why: "sort"},
	{command: "sort -S1b -T . large.txt", why: "sort"},
	{command: "sort -uT. f", why: "sort"},
	{command: "sort --temporary-directory=. f", why: "sort"},
	{command: "sort --temporary-directory . f", why: "sort"},
	{command: "sort --temp=. f", why: "sort"},
	{command: "sort --out f f", why: "sort"},
	{command: "sort --compress=gzip f", why: "sort"},
	// A long option abbreviated, or one that starts with a forbidden name.
	{command: "git grep --open=rm needle", why: "--open-files-in-pager"},
	{command: "git grep --open-files-in-pager foo", why: "--open-files-in-pager"},
	{command: "git grep -nOcat foo", why: "git grep"},
	{command: "git grep -O foo", why: "-O"},
	{command: "git diff --outp=f", why: "--output"},
	{command: "git diff --ext", why: "--ext-diff"},
	{command: "git log --textconv", why: "--textconv"},
	{command: "git log --textc", why: "--textconv"},
	{command: "git show --filters HEAD", why: "--filters"},
	{command: "git show --filt HEAD", why: "--filters"},
	{command: "git log --exec-path=/x", why: "--exec"},
	{command: "git log --exec-p=/x", why: "--exec"},
	{command: "git log --upload-pack=x", why: "--upload-pack"},
	{command: "git log --upload=x", why: "--upload-pack"},
	{command: "git log --receive-pack=x", why: "--receive-pack"},
	{command: "git log --rec=x", why: "--receive-pack"},
	{command: "git log --exec=x", why: "--exec"},
	{command: "git log --exe=x", why: "--exec"},
	{command: "sed -n --in-pl 1p f", why: "sed"},
	{command: "sed -n --file=s.sed f", why: "sed"},
	{command: "sed -n --fi=s.sed f", why: "sed"},
	{command: "tree --outp x", why: "tree"},
	{command: "tree --output x", why: "tree"},
	{command: "file --compile -m x", why: "file"},
	{command: "file --comp -m x", why: "file"},
	{command: "file --uncompress f.gz", why: "file"},
	{command: "file --uncomp f.gz", why: "file"},
	{command: "jq --from-file p.jq f.json", why: "jq"},
	{command: "jq --from p.jq f.json", why: "jq"},
	{command: "jq -rf p.jq f.json", why: "jq"},
	{command: "jq --library-path lib .a f.json", why: "jq"},
	{command: "jq --lib lib .a f.json", why: "jq"},
	{command: "date --se=2020-01-01", why: "date"},
	// git: the global pager option (before the subcommand) and cat-file's
	// batch, filter and unknown forms.
	{command: "git -p log", why: "genel seçenek"},
	{command: "git --paginate status", why: "genel seçenek"},
	{command: "git --pag status", why: "genel seçenek"},
	{command: "git cat-file --batch", why: "cat-file"},
	{command: "git cat-file --batch-check", why: "cat-file"},
	{command: "git cat-file --batch-command", why: "cat-file"},
	{command: "git cat-file --textconv HEAD:f", why: "--textconv"},
	{command: "git cat-file --filters HEAD:f", why: "--filters"},
	{command: "git cat-file --follow-symlinks -p HEAD:f", why: "cat-file"},
	{command: "git cat-file --allow-unknown-type -t x", why: "cat-file"},
	{command: "git cat-file -p", why: "cat-file"},
	{command: "git cat-file -p a b", why: "cat-file"},
	{command: "git cat-file blob HEAD:f", why: "cat-file"},
	{command: "git cat-file -p -- HEAD", why: "cat-file"},
	// rg runs --hostname-bin's program.
	{command: "rg --hostname-bin=whoami --hyperlink-format=default --color=always needle match.txt", why: "rg"},
	{command: "rg --hostname-bin whoami foo", why: "rg"},
	{command: "rg --hostname=whoami foo", why: "rg"},
	{command: "rg --search foo", why: "rg"},
	{command: "rg --pr cat foo", why: "rg"},
	// go: not on the list, whatever the subcommand.
	{command: "go doc fmt.Println", why: "liste dışı komut: go"},
	{command: "go doc -http", why: "liste dışı komut: go"},
	{command: "go version -m x", why: "liste dışı komut: go"},
	{command: "go env -changed", why: "liste dışı komut: go"},
	// tail that follows never ends.
	{command: "tail -f log.txt", why: "tail"},
	{command: "tail -F log.txt", why: "tail"},
	{command: "tail -5f log.txt", why: "tail"},
	{command: "tail +5f log.txt", why: "tail"},
	{command: "tail --follow log.txt", why: "tail"},
	{command: "tail --follow=name log.txt", why: "tail"},
	{command: "tail --fol log.txt", why: "tail"},
	{command: "tail --retry log.txt", why: "tail"},
	{command: "tail --ret log.txt", why: "tail"},
}

func readOnlyRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestReadOnlyBashTable(t *testing.T) {
	if len(readOnlyBashRows) < 80 {
		t.Fatalf("%d rows", len(readOnlyBashRows))
	}
	root := readOnlyRoot(t)
	seen := map[string]bool{}
	for _, row := range readOnlyBashRows {
		key := row.command + "\x00" + row.dir
		if seen[key] {
			t.Errorf("duplicate row %q", row.command)
		}
		seen[key] = true
		got, why := ReadOnlyBash(row.command, row.dir, root)
		if got != row.want {
			t.Errorf("ReadOnlyBash(%q, dir %q) = %v (%s), want %v", row.command, row.dir, got, why, row.want)
			continue
		}
		if got && why != "" {
			t.Errorf("%q: read-only with a reason %q", row.command, why)
		}
		if !got && (why == "" || !strings.Contains(why, row.why)) {
			t.Errorf("%q: reason %q, want it to mention %q", row.command, why, row.why)
		}
	}
}

// rowCommands are the commands of a row: the chain readOnlyChain reads, or
// the whole row as one command when it cannot read it.
func rowCommands(command string) [][]string {
	commands, why := readOnlyChain(command)
	if why != "" {
		return [][]string{strings.Fields(command)}
	}
	out := make([][]string, 0, len(commands))
	for _, c := range commands {
		out = append(out, c.words)
	}
	return out
}

// The table covers the list (fix 1, review 1): every program on it has a row
// that passes, and every option readOnlyForbidden names for it has a row that
// does not - each short letter, each long name written out and abbreviated
// (two letters or more), and each word the program's own check refuses. A
// program or option added to the list without its rows fails here.
func TestReadOnlyBashTableCoversTheList(t *testing.T) {
	type use struct {
		want  bool
		words []string
	}
	byProgram := map[string][]use{}
	for _, row := range readOnlyBashRows {
		for _, words := range rowCommands(row.command) {
			if len(words) > 0 {
				byProgram[words[0]] = append(byProgram[words[0]], use{row.want, words[1:]})
			}
		}
	}
	refused := func(program string, match func(w string) bool) bool {
		for _, u := range byProgram[program] {
			if u.want {
				continue
			}
			for _, w := range u.words {
				if match(w) {
					return true
				}
			}
		}
		return false
	}
	longName := func(w string) (string, bool) {
		name, ok := strings.CutPrefix(w, "--")
		name, _, _ = strings.Cut(name, "=")
		return name, ok && name != ""
	}
	for program := range readOnlyPrograms {
		passes := false
		for _, u := range byProgram[program] {
			passes = passes || u.want
		}
		if !passes {
			t.Errorf("%s: no read-only row", program)
		}
	}
	for program, rule := range readOnlyForbidden {
		if readOnlyPrograms[program] == nil {
			t.Errorf("%s: forbidden options of a program not on the list", program)
		}
		for _, c := range rule.short {
			if !refused(program, func(w string) bool {
				return len(w) > 1 && w[0] == '-' && w[1] != '-' && strings.ContainsRune(w[1:], c)
			}) {
				t.Errorf("%s -%c: no refused row", program, c)
			}
		}
		for _, l := range rule.long {
			if !refused(program, func(w string) bool { name, ok := longName(w); return ok && name == l }) {
				t.Errorf("%s --%s: no refused row", program, l)
			}
			if !refused(program, func(w string) bool {
				name, ok := longName(w)
				return ok && len(name) >= 2 && len(name) < len(l) && strings.HasPrefix(l, name)
			}) {
				t.Errorf("%s --%s: no refused row with an abbreviation", program, l)
			}
		}
		for _, word := range rule.words {
			if !refused(program, func(w string) bool { return strings.HasPrefix(w, word) }) {
				t.Errorf("%s %s: no refused row", program, word)
			}
		}
	}
}

// Without a known session root nothing is read-only: a cd or a workdir could
// not be judged.
func TestReadOnlyBashNeedsARoot(t *testing.T) {
	if ok, why := ReadOnlyBash("ls", "", ""); ok || why == "" {
		t.Fatalf("no root: %v %q", ok, why)
	}
}

// A read-only command is one that a standing permission could cover and
// auto_risky would not ask about: being read-only never widens anything
// H5.1b or auto_risky decided.
func TestReadOnlyBashImpliesNoOnceNoRiskNoBlock(t *testing.T) {
	root := readOnlyRoot(t)
	for _, row := range readOnlyBashRows {
		if ok, _ := ReadOnlyBash(row.command, row.dir, root); !ok {
			continue
		}
		if _, blocked := Blocked(row.command); blocked {
			t.Errorf("%q is read-only and blocked", row.command)
		}
		if RiskyIn(row.command, root, row.dir) {
			t.Errorf("%q is read-only and auto_risky asks", row.command)
		}
	}
}

// Acceptance 7: the tier is used by the plan lock only. Out of plan mode a
// read-only command is decided exactly as before: ask mode still asks about
// every one of them, and its signatures and once-only verdict are planBash's.
func TestReadOnlyChangesNoGateDecision(t *testing.T) {
	root := readOnlyRoot(t)
	gate := NewGate(nil, WithApprovalMode(agents.ApprovalModeAsk), WithWorkdir(root))
	for _, row := range readOnlyBashRows {
		if !row.want {
			continue
		}
		in, _ := json.Marshal(map[string]string{"command": row.command, "workdir": row.dir})
		call := tools.Call{Name: tools.ToolBash, Input: in}
		req, ask := gate.WouldAsk(call)
		if !ask {
			t.Errorf("%q: ask mode no longer asks", row.command)
		}
		if got, want := strings.Join(req.Signatures, ","), strings.Join(Classify(call).Signatures, ","); got != want {
			t.Errorf("%q: signatures %s, want %s", row.command, got, want)
		}
	}
}

type notShellTool struct{ name string }

func (n notShellTool) Name() string { return n.name }
func (n notShellTool) Schema() tools.Schema {
	return tools.Schema{Name: n.name, Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (n notShellTool) Execute(context.Context, json.RawMessage) tools.Result { return tools.Ok("") }

// CallTier narrows one call: a read-only Bash command is read, any other Bash
// call exec; every other tool keeps its tools.TierOf tier; a tool that is
// only named Bash is not the shell tool and stays exec.
func TestCallTier(t *testing.T) {
	root := readOnlyRoot(t)
	wd, err := tools.NewWorkdir(root)
	if err != nil {
		t.Fatal(err)
	}
	bash := tools.NewBash(wd)
	for _, tc := range []struct {
		name  string
		tool  tools.Tool
		input string
		want  tools.Tier
		why   string
	}{
		{"read-only bash", bash, `{"command":"git status"}`, tools.TierRead, ""},
		{"read-only bash in sub", bash, `{"command":"ls","workdir":"sub"}`, tools.TierRead, ""},
		{"writing bash", bash, `{"command":"ls > f"}`, tools.TierExec, "yönlendirme"},
		{"background bash", bash, `{"command":"ls","run_in_background":true}`, tools.TierExec, "arka plan"},
		{"bad input", bash, `[]`, tools.TierExec, ""},
		{"write", tools.NewWriteFile(wd), `{"path":"a"}`, tools.TierWrite, ""},
		{"read", tools.NewReadFile(wd), `{"path":"a"}`, tools.TierRead, ""},
		{"named Bash, not the shell", notShellTool{tools.ToolBash}, `{"command":"ls"}`, tools.TierExec, ""},
		{"unknown", nil, `{}`, tools.TierExec, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, why := CallTier(tc.tool, tools.Call{Name: tools.ToolBash, Input: json.RawMessage(tc.input)}, root)
			if got != tc.want || !strings.Contains(why, tc.why) {
				t.Fatalf("CallTier = %s %q, want %s %q", got, why, tc.want, tc.why)
			}
		})
	}
}
