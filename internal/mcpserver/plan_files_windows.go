//go:build windows

package mcpserver

import "os"

// Plan files are not offered on Windows: a hard link cannot be told from here
// and os.Root does not bound it, so the plan bridge stays read-only there.
const planFilesSupported = false

// linkCount is not measured on Windows.
func linkCount(os.FileInfo) uint64 { return 1 }

const noFollow = 0
