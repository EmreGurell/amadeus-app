//go:build !unix

package lsp

import "os"

// No cage runs here, so no server does; the fstat check still applies.
func openNoFollow(path string) (*os.File, error) { return os.Open(path) }
