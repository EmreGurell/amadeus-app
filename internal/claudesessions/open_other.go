//go:build !unix

package claudesessions

import (
	"errors"
	"os"
)

const readNoFollow = os.O_RDONLY

// openNoFollow: without O_NOFOLLOW the source cannot be opened safely, so the
// feature is not offered on this platform.
func openNoFollow(string) (*os.File, error) {
	return nil, errors.New("claudesessions: not supported on this platform")
}
