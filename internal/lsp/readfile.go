package lsp

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// What ReadRegular says instead of content.
var (
	ErrNotRegular   = errors.New("dosya düzenli değil")
	ErrFileTooLarge = errors.New("dosya çok büyük")
)

// ReadRegular reads a regular file of at most max bytes through ONE handle: it
// is opened without following a link in the last component and without
// blocking on a FIFO, fstat decides what it is, and the read stops at max+1
// bytes. Nothing is checked on the path and then opened again.
func ReadRegular(path string, max int64) ([]byte, error) {
	f, err := openNoFollow(path)
	if err != nil {
		return nil, fmt.Errorf("dosya okunamadı: %w", err)
	}
	defer f.Close()
	return readCapped(f, max)
}

func readCapped(f *os.File, max int64) ([]byte, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("dosya okunamadı: %w", err)
	}
	if !st.Mode().IsRegular() {
		return nil, ErrNotRegular
	}
	if st.Size() > max {
		return nil, ErrFileTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, fmt.Errorf("dosya okunamadı: %w", err)
	}
	if int64(len(data)) > max {
		return nil, ErrFileTooLarge
	}
	return data, nil
}
