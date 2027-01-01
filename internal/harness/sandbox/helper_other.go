//go:build !linux

package sandbox

import (
	"fmt"
	"os"
)

func helperMain([]string) {
	fmt.Fprintln(os.Stderr, "sandbox-exec: only on Linux")
	os.Exit(126)
}
