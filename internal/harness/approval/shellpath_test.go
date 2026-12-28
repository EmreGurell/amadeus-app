package approval

import "testing"

func TestGitShellPath(t *testing.T) {
	for word, want := range map[string]string{
		"a/b": "a/b", "C:/x": "C:/x", "//host/share": "//host/share",
		"/c/Users/x/.ssh/id": "C:/Users/x/.ssh/id", "/d": "D:/", "/cygdrive/e/y": "E:/y",
		"/tmp": "T:/temp", "/tmp/a": "T:/temp/a", "/tmpx": "C:/tmpx", "/etc/passwd": "C:/etc/passwd", "/": "C:/",
	} {
		if got := gitShellPath(word, "T:/temp", ""); got != want {
			t.Errorf("%s = %s, want %s", word, got, want)
		}
	}
}
