package filechange

import (
	"io"
	"os"
	"strings"
)

const (
	// MaxDiffBytes bounds file contents before line splitting and diff measurement.
	MaxDiffBytes = 1 << 20
	maxDiffCells = 1_000_000
)

// ReadBounded reads a file up to MaxDiffBytes, returning os.ErrInvalid if it is larger.
func ReadBounded(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > int64(MaxDiffBytes) {
		return nil, os.ErrInvalid
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	return readBounded(file)
}

func readBounded(reader io.Reader) ([]byte, error) {
	content, err := io.ReadAll(io.LimitReader(reader, int64(MaxDiffBytes)+1))
	if err != nil {
		return nil, err
	}
	if len(content) > MaxDiffBytes {
		return nil, os.ErrInvalid
	}
	return content, nil
}

type Change struct {
	Path       string `json:"path"`
	Insertions int    `json:"insertions"`
	Deletions  int    `json:"deletions"`
}

func Measure(path, before, after string) (Change, bool) {
	if len(before) > MaxDiffBytes || len(after) > MaxDiffBytes {
		return Change{}, false
	}
	if before == "" {
		return Change{Path: path, Insertions: lineCount(after)}, true
	}
	if after == "" {
		return Change{Path: path, Deletions: lineCount(before)}, true
	}
	oldLines, newLines := lines(before), lines(after)
	if int64(len(oldLines))*int64(len(newLines)) > maxDiffCells {
		return Change{}, false
	}
	columns := len(newLines) + 1
	dp := make([]uint32, (len(oldLines)+1)*columns)
	for oldIndex := len(oldLines) - 1; oldIndex >= 0; oldIndex-- {
		for newIndex := len(newLines) - 1; newIndex >= 0; newIndex-- {
			cell := oldIndex*columns + newIndex
			if oldLines[oldIndex] == newLines[newIndex] {
				dp[cell] = dp[(oldIndex+1)*columns+newIndex+1] + 1
			} else {
				down := dp[(oldIndex+1)*columns+newIndex]
				right := dp[cell+1]
				if down > right {
					dp[cell] = down
				} else {
					dp[cell] = right
				}
			}
		}
	}
	common := int(dp[0])
	return Change{Path: path, Insertions: len(newLines) - common, Deletions: len(oldLines) - common}, true
}

func lineCount(content string) int {
	if content == "" {
		return 0
	}
	count := strings.Count(content, "\n")
	if !strings.HasSuffix(content, "\n") {
		count++
	}
	return count
}

func lines(content string) []string {
	if content == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(content, "\n"), "\n")
}
