//go:build !unix

package computer

// The driver runs on macOS only (EnableComputer).
func pidGone(int) bool { return false }

func stopPID(int, bool) {}
