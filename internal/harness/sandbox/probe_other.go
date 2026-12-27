//go:build !darwin

package sandbox

// probeSystem: only macOS has a cage in this slice (Linux is H5.2d).
func probeSystem() (bool, string) {
	return false, "the Bash sandbox is only available on macOS"
}
