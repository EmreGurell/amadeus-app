package filechange

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadBoundedEnforcesByteLimit(t *testing.T) {
	t.Run("accepts exact limit", func(t *testing.T) {
		content, err := readBounded(bytes.NewReader(make([]byte, MaxDiffBytes)))
		if err != nil {
			t.Fatalf("readBounded() error = %v", err)
		}
		if len(content) != MaxDiffBytes {
			t.Fatalf("readBounded() bytes = %d, want %d", len(content), MaxDiffBytes)
		}
	})

	t.Run("reads at most limit plus one for oversized input", func(t *testing.T) {
		const extraBytes = 4096
		reader := bytes.NewReader(make([]byte, MaxDiffBytes+extraBytes))
		_, err := readBounded(reader)
		if !errors.Is(err, os.ErrInvalid) {
			t.Fatalf("readBounded() error = %v, want %v", err, os.ErrInvalid)
		}
		if remaining := reader.Len(); remaining != extraBytes-1 {
			t.Fatalf("unread input bytes = %d, want %d", remaining, extraBytes-1)
		}
	})
}

func TestReadBoundedRejectsOversizedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.txt")
	if err := os.WriteFile(path, make([]byte, MaxDiffBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBounded(path); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("ReadBounded() error = %v, want %v", err, os.ErrInvalid)
	}
}

func TestMeasureSkipsOversizedNewFileBeforeSplittingLines(t *testing.T) {
	content := strings.Repeat("line\n", MaxDiffBytes/4+1)
	if len(content) <= MaxDiffBytes {
		t.Fatalf("fixture size = %d bytes, want more than %d", len(content), MaxDiffBytes)
	}

	change, ok := Measure("large.txt", "", content)
	if ok || change.Path != "" {
		t.Fatalf("Measure oversized file = %+v, %t; want omitted file card", change, ok)
	}
}

func TestMeasureCountsAddedAndDeletedFilesWithoutLCS(t *testing.T) {
	tests := []struct {
		name       string
		before     string
		after      string
		insertions int
		deletions  int
	}{
		{name: "added", after: "one\ntwo\n", insertions: 2},
		{name: "deleted", before: "one\ntwo\n", deletions: 2},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			change, ok := Measure("change.txt", test.before, test.after)
			if !ok {
				t.Fatal("Measure returned false for an in-budget one-sided change")
			}
			if change.Path != "change.txt" || change.Insertions != test.insertions || change.Deletions != test.deletions {
				t.Fatalf("Measure = %+v", change)
			}
		})
	}
}
