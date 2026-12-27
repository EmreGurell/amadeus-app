//go:build !unix

package secretenv

// Init is a no-op where there is no exec to replace the process image.
func Init(logf func(format string, args ...any)) {}
