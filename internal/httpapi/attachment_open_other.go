//go:build !unix

package httpapi

import "os"

// openAttachmentNoFollow: no O_NOFOLLOW here. The caller still checks that
// the opened handle is the file it saw without following links.
func openAttachmentNoFollow(path string) (*os.File, error) { return os.Open(path) }

// fileLinkCount: not known here.
func fileLinkCount(os.FileInfo) (links uint64, known bool) { return 0, false }
