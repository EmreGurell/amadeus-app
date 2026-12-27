package main

// `amadeus hooks` (H8.1a): what hooks.json loads, without running any of it.

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"

	"amadeus/internal/harness/hooks"
)

func runHooks(args []string, out, errOut io.Writer) error {
	flags := flag.NewFlagSet("hooks", flag.ContinueOnError)
	flags.SetOutput(errOut)
	stateDir := flags.String("state-dir", filepath.Join(amadeusHome(), "harness"), "hooks.json'ın bulunduğu durum dizini (gateway için onun -harness-dir'i)")
	if err := flags.Parse(args); err != nil {
		return errSilent{err}
	}
	if flags.NArg() > 0 {
		return errors.New("kullanım: amadeus hooks [-state-dir <dir>]")
	}
	path := filepath.Join(*stateDir, hooks.FileName)
	file, err := hooks.Read(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		fmt.Fprintf(out, "hook tanımlı değil\ndosya: %s\n", path)
		return nil
	case err != nil:
		fmt.Fprintf(out, "dosya: %s\nhook dosyası yok sayıldı: %v\n", path, err)
		return nil
	}
	fmt.Fprintf(out, "dosya: %s\nyüklenen hook: %d\n", path, len(file.Hooks))
	for _, h := range file.Hooks {
		if h.Event == hooks.EventStop {
			// No tool to match and nothing to block.
			fmt.Fprintf(out, "  %q olay=%s süre=%s\n    komut: %q\n", h.Name, h.Event, h.Timeout, h.Command)
			continue
		}
		matcher, failure := h.Matcher, "geçir"
		if matcher == "" {
			matcher = "*"
		}
		if h.BlockOnFailure {
			failure = "engelle"
		}
		fmt.Fprintf(out, "  %q olay=%s matcher=%q süre=%s bozulursa=%s\n    komut: %q\n",
			h.Name, h.Event, matcher, h.Timeout, failure, h.Command)
	}
	if len(file.Invalid) > 0 {
		fmt.Fprintf(out, "yüklenmeyen giriş: %d\n", len(file.Invalid))
		for _, why := range file.Invalid {
			fmt.Fprintf(out, "  %s\n", why)
		}
	}
	for _, event := range file.Unsupported {
		fmt.Fprintf(out, "desteklenmiyor: %q olayı yüklenmedi\n", event)
	}
	return nil
}
