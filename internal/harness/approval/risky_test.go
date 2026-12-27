package approval

import (
	"strings"
	"testing"
)

func TestRiskyRuleTable(t *testing.T) {
	cases := []struct{ name, risky, ordinary string }{
		{"git push", "git push origin main", "git status"},
		{"git hard reset", "git reset --hard HEAD", "git reset --soft HEAD"},
		{"git clean", "git clean -fd", "git diff --stat"},
		{"git discard", "git checkout -- file.go", "git checkout feature"},
		{"git delete branch", "git branch -D old", "git branch -d old"},
		{"git rewrite", "git rebase main", "git log -3"},
		{"rm", "rm note.md", "rmdir empty"},
		{"sudo", "sudo go build", "echo sudo"},
		{"remote shell/copy", "ssh example.test uptime", "echo ssh"},
		{"download", "curl https://example.test/data", "echo curl"},
		{"package publish", "npm publish", "npm run build"},
		{"container", "docker ps", "echo docker"},
		{"process signal", "kill 123", "echo kill"},
		{"launchctl", "launchctl list", "echo launchctl"},
		{"brew remove", "brew uninstall sample", "brew list"},
		{"permissions", "chmod -R 755 local", "chmod 644 local"},
		{"GitHub mutation", "gh pr merge 1", "gh pr view 1"},
	}
	if len(cases) != len(riskyRules) {
		t.Fatal("every rule needs a positive and a negative example")
	}
	for index, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if riskyRules[index].name != test.name || !riskyRules[index].re.MatchString(test.risky) || riskyRules[index].re.MatchString(test.ordinary) {
				t.Fatal("rule table coverage mismatch")
			}
			if !Risky(test.risky, "/workspace") {
				t.Errorf("%q must ask", test.risky)
			}
			if Risky(test.ordinary, "/workspace") {
				t.Errorf("%q must automate", test.ordinary)
			}
		})
	}
}

var riskyShellCases = []struct {
	command string
	risky   bool
}{
	{"git restore file.go", true}, {"git filter-branch HEAD", true},
	{"scp local example.test:/tmp/local", true}, {"sftp example.test", true},
	{"rsync local example.test:/tmp/local", true}, {"rsync local /tmp/local", false},
	{"wget https://example.test/data", true}, {"yarn publish", true}, {"pnpm publish", true},
	{"podman ps", true}, {"pkill sample", true}, {"killall sample", true},
	{"brew remove sample", true}, {"chown user local", true},
	{"gh pr close 1", true}, {"gh release list", true},
	{"gh repo delete sample", true}, {"gh repo create sample", true}, {"gh repo view sample", false},
	{"go build && git push", true}, {"go build || git push", true},
	{"go build; git push", true}, {"printf data | curl https://example.test", true},
	{"go build && go test ./... || echo failed; printf ok | cat", false},
	{"echo 'git push notları'", false}, {"echo \"git push notları\"", false},
	{"echo '$(git push)'", false}, {"echo $(git push)", true},
	{"echo \"$(git push)\"", true}, {"echo $(git status)", false},
	{"echo \"$(printf '%s' $(git status))\"", false},
	{"git -C /workspace push", true}, {"/usr/bin/git --no-pager status", false},
	{"cp file /etc/file", true}, {"mv file /etc/file", true},
	{"cp file /workspace/copy", false}, {"mv file /tmp/copy", false},
	{"cp -t /etc file", true}, {"cp --target-directory=/tmp file", false},
	{"echo data > /etc/file", true}, {"echo data >> /etc/file", true},
	{"echo data > /workspace/file", false}, {"echo data >> /tmp/file", false},
	{"> /workspace/file", false}, {"> /etc/file", true},
	{"echo data >/dev/null", false}, {"go build 2>&1", false},
	{"go build >/dev/null 2>&1 && go test ./...", false},
	{"cp file ../outside", true}, {"echo data > /workspace-other/file", true},
	{"echo data >/tmp-other/file", true}, {"echo data > /workspace/../outside", true},
	{"cd sub && echo data > ../../outside", true},
	{"cat <<'EOF' > /tmp/file\ngit push && rm file\nEOF", false},
	{"cat <<EOF > file\nplain text\nEOF", false},
	{"cat <<EOF > file\n$(git status)\nEOF", false},
	{"cat <<EOF > file\n$(git push)\nEOF", true},
	{"cat <<-EOF\n\tplain text\n\tEOF", false},
	{"cat <<EOF\nunclosed", true}, {"echo 'unclosed", true},
	{"echo he\"llo\"", true}, {"echo escaped\\ word", true},
	{"echo $VARIABLE", true}, {"echo `git push`", true},
	{"bash -c 'git push'", true}, {"(git push)", true},
	{"if true; then git push; fi", true}, {"! git push", true},
}

func TestRiskyShellAndWriteTargets(t *testing.T) {
	root, _ := riskyTestWorkspace(t)
	for _, test := range riskyShellCases {
		t.Run(test.command, func(t *testing.T) {
			command := strings.ReplaceAll(test.command, "/workspace", root)
			if got := Risky(command, root); got != test.risky {
				t.Errorf("Risky = %v, want %v", got, test.risky)
			}
		})
	}
}
