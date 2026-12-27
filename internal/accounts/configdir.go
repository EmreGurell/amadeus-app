package accounts

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// A config directory is per-machine; the roster naming it is not.
//
// An account row travels between machines - the dashboard is its source of
// truth and every gateway bootstraps the same roster - but the directory
// holding that account's CLI credentials only exists on the machine its login
// ran on. Reading an absolute path out of the roster therefore hands a Linux
// server a macOS path: measured 2026-09-04 on the live gateway, the CLI ran
// with a CLAUDE_CONFIG_DIR that did not exist, lost its identity and exited 1
// in 692 ms.
//
// So the directory is derived on the machine that runs the CLI, from that
// machine's own -accounts-config-base-dir: <base>/<account_id>, which is the
// very path internal/accountauth's login flow already writes into. Account.
// ConfigPath stays readable as a legacy fallback for installs that predate
// this, and is never written back to the shared roster.

// DefaultConfigBaseDir is what every binary's config-base-dir flag defaults
// to, so the derived path is the same one the login flow used.
const DefaultConfigBaseDir = "accounts"

// ErrNoConfigDir is returned by ResolveConfigDir when neither the derived
// directory nor a usable legacy config_path exists on this machine. Callers
// surface it instead of running a CLI against a directory that isn't there -
// that silent failure is what this file exists to prevent.
var ErrNoConfigDir = errors.New("accounts: hesabın config dizini bu makinede yok")

// ConfigDir is one resolved config directory plus how it was reached.
type ConfigDir struct {
	// Path is the directory to hand the CLI (CLAUDE_CONFIG_DIR/CODEX_HOME).
	Path string
	// Legacy is true when Path came from the account record's config_path
	// rather than being derived on this machine.
	Legacy bool
	// Warning is a ready-to-log single line, non-empty exactly when Legacy.
	// Falling back must never be silent: the same account resolves elsewhere
	// on another machine, and that is worth one line in the log.
	Warning string
}

// ValidateAccountID keeps an account id usable as a single path component.
//
// The id arrives from the shared roster and is joined onto the config base
// dir, so "../../etc" would turn a roster row into a way to aim a CLI's
// config dir - and the login flow's MkdirAll - anywhere on the machine. Same
// reasoning and same shape as validateSecretRef.
func ValidateAccountID(id string) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("hesap id'si boş")
	}
	if id == "." || id != filepath.Clean(id) || strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
		return fmt.Errorf("hesap id'si tek bir yol bileşeni olmalı, yol değil: %q", id)
	}
	return nil
}

// DeriveConfigDir returns <baseDir>/<id> as an absolute path, without
// touching the filesystem - the login flow needs the path before the
// directory exists.
func DeriveConfigDir(baseDir, id string) (string, error) {
	if strings.TrimSpace(baseDir) == "" {
		return "", errors.New("accounts: config taban dizini yapılandırılmamış (-accounts-config-base-dir)")
	}
	if err := ValidateAccountID(id); err != nil {
		return "", fmt.Errorf("accounts: %w", err)
	}
	return absConfigDir(filepath.Join(baseDir, id))
}

// absConfigDir anchors a config directory to the process that resolved it.
//
// The base dir defaults to the relative "accounts", and a config_path in the
// roster may be relative too. A relative value means "under the current
// working directory" - but the consumers do not share one: the login flow's
// MkdirAll and the native engine's auth.json read run in the gateway's own
// directory, while the CLI subprocess runs with cmd.Dir set to the request's
// workdir, which is a different project entirely. Handing a relative value to
// CLAUDE_CONFIG_DIR/CODEX_HOME therefore points each consumer at a DIFFERENT
// directory - the same class of bug as the machine-specific path this file
// exists to fix, one level down. Absolute is the only form that means the
// same thing everywhere, so both the derived and the legacy path get resolved
// here, against the launching process's working directory.
func absConfigDir(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("accounts: config dizini mutlak yola çevrilemedi (%s): %w", path, err)
	}
	return abs, nil
}

// ResolveConfigDir picks the config directory to run account a with.
//
// Precedence: the derived <baseDir>/<a.ID> when it exists, then the record's
// own config_path when that exists and is a directory, then an explicit
// error. A rejected id or an unconfigured base dir errors outright and never
// falls through to the record's path - a rejected id is exactly the case
// where the record must not get to choose the directory.
func ResolveConfigDir(baseDir string, a Account) (ConfigDir, error) {
	derived, err := DeriveConfigDir(baseDir, a.ID)
	if err != nil {
		return ConfigDir{}, err
	}
	if isDir(derived) {
		return ConfigDir{Path: derived}, nil
	}

	legacy := strings.TrimSpace(a.ConfigPath)
	if legacy != "" {
		// Absolute for the same reason the derived path is: a relative
		// config_path would follow whichever process happened to read it.
		legacyAbs, err := absConfigDir(legacy)
		if err != nil {
			return ConfigDir{}, err
		}
		if isDir(legacyAbs) {
			return ConfigDir{
				Path:   legacyAbs,
				Legacy: true,
				Warning: fmt.Sprintf("accounts: %s: türetilmiş config dizini yok (%s), kayıttaki legacy config_path kullanılıyor: %s",
					a.ID, derived, legacyAbs),
			}, nil
		}
	}

	recorded := "kayıtta config_path yok"
	if legacy != "" {
		recorded = fmt.Sprintf("kayıttaki config_path (%s) bu makinede bir dizin değil", legacy)
	}
	return ConfigDir{}, fmt.Errorf("%w: %s: türetilmiş dizin %s yok, %s - bu hesapla bu makinede giriş yapılmamış olabilir",
		ErrNoConfigDir, a.ID, derived, recorded)
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
