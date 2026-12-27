//go:build !darwin

package worktree

import "os"

func cloneInto(_, _ *os.File, _ string) bool { return false }

var cloneDirInto = func(_, _ *os.File, _ string) bool { return false }
