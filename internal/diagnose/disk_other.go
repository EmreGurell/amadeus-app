//go:build !windows

package diagnose

// Elsewhere df tells it.
func freeBytes(string) (uint64, bool) { return 0, false }
