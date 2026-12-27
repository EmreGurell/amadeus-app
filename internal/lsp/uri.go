package lsp

import (
	"net/url"
	"path/filepath"
	"strings"
)

func fileURI(path string) string {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	return u.String()
}

// pathOfURI is the file path of a file: URI; ok is false for any other scheme.
func pathOfURI(uri string) (string, bool) {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || u.Path == "" {
		return "", false
	}
	if u.Host != "" && u.Host != "localhost" {
		return "", false
	}
	return filepath.Clean(filepath.FromSlash(strings.TrimSuffix(u.Path, "/"))), true
}
