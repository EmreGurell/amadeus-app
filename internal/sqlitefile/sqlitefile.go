// Package sqlitefile names a database file for SQLite.
package sqlitefile

import (
	"net/url"
	"path/filepath"
	"strings"
)

// DSN is the file: address of path with params. A Windows path (C:\x) needs a
// slash in front, or its drive is read as the address's host.
func DSN(path, params string) string {
	path = filepath.ToSlash(path)
	if len(path) > 1 && path[1] == ':' && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: params}
	return u.String()
}
