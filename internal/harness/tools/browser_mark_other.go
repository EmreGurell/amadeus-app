//go:build !darwin

package tools

import "os"

func markDownloaded(*os.File) {}
