package environment

import "runtime"

// Kept apart so tests can pin the reported platform without depending on
// the host they run on.
var (
	runtimeGOOS   = runtime.GOOS
	runtimeGOARCH = runtime.GOARCH
)
