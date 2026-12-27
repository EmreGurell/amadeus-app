package main

import (
	"context"
	"strings"
	"testing"
)

func runArgs(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut strings.Builder
	err := run(context.Background(), args, strings.NewReader(""), &out, &errOut)
	return out.String(), errOut.String(), err
}

func TestNoArgsPrintsUsage(t *testing.T) {
	out, _, err := runArgs(t)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, want := range []string{"chat", "mcp-serve", "AMADEUS_HOME"} {
		if !strings.Contains(out, want) {
			t.Errorf("kullanım metni %q içermiyor:\n%s", want, out)
		}
	}
}

func TestHelpAndVersion(t *testing.T) {
	for _, arg := range []string{"help", "-h", "--help"} {
		out, _, err := runArgs(t, arg)
		if err != nil {
			t.Fatalf("run(%q): %v", arg, err)
		}
		if !strings.Contains(out, "amadeus chat") {
			t.Errorf("run(%q) kullanım yazmadı", arg)
		}
	}
	for _, arg := range []string{"version", "-v", "--version"} {
		out, _, err := runArgs(t, arg)
		if err != nil {
			t.Fatalf("run(%q): %v", arg, err)
		}
		if strings.TrimSpace(out) == "" {
			t.Errorf("run(%q) sürüm yazmadı", arg)
		}
	}
}

// A typo must name itself and point at help, not dump usage as though nothing
// were wrong.
func TestUnknownCommandIsAnError(t *testing.T) {
	_, _, err := runArgs(t, "chatt")
	if err == nil {
		t.Fatal("bilinmeyen komut kabul edildi")
	}
	if !strings.Contains(err.Error(), "chatt") || !strings.Contains(err.Error(), "help") {
		t.Errorf("hata = %v", err)
	}
}

// A flag parse failure has already printed its own usage; repeating it would
// print the same complaint twice.
func TestFlagErrorsAreNotReportedTwice(t *testing.T) {
	var out, errOut strings.Builder
	err := run(context.Background(), []string{"chat", "-bilinmeyen-bayrak"},
		strings.NewReader(""), &out, &errOut)

	if err == nil {
		t.Fatal("geçersiz bayrak kabul edildi")
	}
	var silent errSilent
	if !asSilent(err, &silent) {
		t.Errorf("hata errSilent değil: %T", err)
	}
	if !strings.Contains(errOut.String(), "bilinmeyen-bayrak") {
		t.Errorf("flag paketi kendi hatasını yazmadı:\n%s", errOut.String())
	}
}

func asSilent(err error, target *errSilent) bool {
	s, ok := err.(errSilent)
	if ok {
		*target = s
	}
	return ok
}
