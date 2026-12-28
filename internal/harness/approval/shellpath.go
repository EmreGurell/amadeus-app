package approval

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// shellPath is the path a word of a command names on this system. Windows runs
// commands in Git's shell, whose absolute paths (/c/Users, /tmp, /etc) are not
// absolute for filepath: joined to the working directory they would all look
// as if they lay inside it.
func shellPath(word string) string {
	if runtime.GOOS != "windows" {
		return word
	}
	return filepath.FromSlash(gitShellPath(word, os.TempDir(), os.Getenv("SystemDrive")))
}

func gitShellPath(word, temp, drive string) string {
	if !strings.HasPrefix(word, "/") || strings.HasPrefix(word, "//") {
		return word
	}
	rest := strings.TrimPrefix(word, "/cygdrive")
	if len(rest) > 1 && rest[0] == '/' && (len(rest) == 2 || rest[2] == '/') {
		if c := rest[1] | 0x20; c >= 'a' && c <= 'z' {
			return strings.ToUpper(rest[1:2]) + ":/" + strings.TrimPrefix(rest[2:], "/")
		}
	}
	if word == "/tmp" || strings.HasPrefix(word, "/tmp/") {
		return temp + strings.TrimPrefix(word, "/tmp")
	}
	// Git's own folder, wherever that is: outside every project.
	if drive == "" {
		drive = "C:"
	}
	return drive + word
}
