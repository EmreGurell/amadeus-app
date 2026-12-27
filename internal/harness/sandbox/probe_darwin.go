//go:build darwin

package sandbox

import (
	"context"
	"fmt"
	"strings"
	"time"

	"amadeus/internal/envfilter"
)

// probeSystem tries the real thing once: a no-op command under a trivial
// profile. It fails when sandbox-exec is missing, or when the gateway itself
// already runs inside a sandbox (Seatbelt does not nest: the second
// sandbox_apply answers "Operation not permitted").
func probeSystem() (bool, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := envfilter.CommandContext(ctx, execPath, "-p", "(version 1)(allow default)", "/usr/bin/true").CombinedOutput()
	if err == nil {
		return true, ""
	}
	msg := strings.TrimSpace(string(out))
	switch {
	case strings.Contains(msg, "Operation not permitted"):
		return false, "the gateway itself runs inside a sandbox (Seatbelt does not nest)"
	case ctx.Err() != nil:
		return false, "sandbox-exec did not answer in time"
	case msg != "":
		return false, fmt.Sprintf("sandbox-exec failed: %s", firstLine(msg))
	}
	return false, fmt.Sprintf("sandbox-exec failed: %v", err)
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
