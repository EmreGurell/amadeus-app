//go:build !darwin && !linux

package sandbox

// probeSystem: there is no cage here.
func probeSystem() (bool, string) {
	return false, "the Bash sandbox is only available on macOS and Linux"
}
