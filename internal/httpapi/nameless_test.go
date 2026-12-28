package httpapi

import (
	"io"
	"os"
	"testing"
)

func TestNamelessFileLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	file, err := namelessFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("x"); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(file); err != nil || string(data) != "x" {
		t.Fatalf("%q %v", data, err)
	}
	_ = file.Close()
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}
