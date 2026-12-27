//go:build !unix

package instructions

import "os"

// openNoFollow: no O_NOFOLLOW / O_NONBLOCK here. The caller still rejects
// non-regular files on the opened handle.
func openNoFollow(path string) (*os.File, error) { return os.Open(path) }
