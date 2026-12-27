//go:build unix

package lsp

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestReadRegularRefusesALinkInTheLastComponent(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(target, []byte("hidden"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if data, err := ReadRegular(link, 1024); err == nil {
		t.Fatalf("a symbolic link was followed: %q", data)
	}
	if data, err := ReadRegular(target, 1024); err != nil || string(data) != "hidden" {
		t.Fatalf("%q, %v", data, err)
	}
}

func TestReadRegularDoesNotBlockOnAFifo(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() { _, err := ReadRegular(fifo, 1024); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotRegular) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the open blocked on a FIFO")
	}
}

func TestReadRegularCapIsInclusiveAndOneByteMoreFails(t *testing.T) {
	dir := t.TempDir()
	exact := filepath.Join(dir, "exact")
	over := filepath.Join(dir, "over")
	if err := os.WriteFile(exact, bytes.Repeat([]byte("a"), 100), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(over, bytes.Repeat([]byte("a"), 101), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, err := ReadRegular(exact, 100); err != nil || len(data) != 100 {
		t.Fatalf("%d, %v", len(data), err)
	}
	if _, err := ReadRegular(over, 100); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

// A file that grows after the size check must still stop at the cap: the read
// itself is bounded, not only the fstat.
func TestReadCappedBoundsTheReadNotOnlyTheStat(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "grown"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(bytes.Repeat([]byte("a"), 500)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := readCapped(f, 100); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("err = %v", err)
	}
}
