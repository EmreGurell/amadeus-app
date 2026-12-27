//go:build !darwin && !linux

package accounts

import "os"

const codexHomeOwnershipSupported = false

func codexHomeOwnedByCurrentUser(os.FileInfo) bool { return false }
