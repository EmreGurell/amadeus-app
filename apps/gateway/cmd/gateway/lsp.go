package main

import (
	"os"
	"path/filepath"
	"strings"

	"amadeus/internal/lsp"
)

const (
	lspEnv          = "AMADEUS_LSP"
	lspDirEnv       = "AMADEUS_LSP_DIR"
	lspAfterEditEnv = "AMADEUS_LSP_AFTER_EDIT"
)

// lspAfterEditEnabled is the switch of the note of a file's errors after Edit
// and Write (H8.4b): -lsp-after-edit or AMADEUS_LSP_AFTER_EDIT=1. Off by
// default, fixed for the gateway's lifetime, and of no effect without -lsp.
func lspAfterEditEnabled(flagValue bool, getenv func(string) string) bool {
	return flagValue || envTruthy(getenv(lspAfterEditEnv))
}

// lspAfterEditIgnoredLine is the one log line for -lsp-after-edit given
// without -lsp; empty when there is nothing to say.
func lspAfterEditIgnoredLine(afterEdit, lspOn bool) string {
	if afterEdit && !lspOn {
		return "gateway: -lsp-after-edit açık ama -lsp kapalı; düzenleme sonrası hata notu açılmadı"
	}
	return ""
}

// lspManifestWarning is the one log line for -lsp on a directory without a
// usable manifest (the tool would answer "not installed" to every call);
// empty when the manifest loads. The path is not part of it.
func lspManifestWarning(dir string) string {
	if _, err := lsp.LoadManifest(dir); err != nil {
		return "gateway: -lsp açık ama LSP dizininde manifest yok ya da okunamıyor; dil sunucuları kurulu değil, LSP aracı \"Dil desteği kurulu değil\" der (deploy/local/install-lsp.sh ile kur)"
	}
	return ""
}

// lspEnabled is the single switch of the LSP tool (H8.4a): the -lsp flag or
// AMADEUS_LSP=1. Off by default and fixed for the gateway's lifetime, so a
// session's tool list stays the same between turns.
func lspEnabled(flagValue bool, getenv func(string) string) bool {
	return flagValue || envTruthy(getenv(lspEnv))
}

// lspDirSetting is the managed directory of the language servers: -lsp-dir,
// else AMADEUS_LSP_DIR, else ~/.amadeus/lsp. Empty when none can be named.
func lspDirSetting(flagValue string, getenv func(string) string, home string) string {
	for _, v := range []string{flagValue, getenv(lspDirEnv)} {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".amadeus", "lsp")
}

func lspHome() string {
	home, _ := os.UserHomeDir()
	return home
}
