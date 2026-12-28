package accounts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"amadeus/internal/harness/provider/openaicompat/preset"
)

// The keys the gateway itself writes (H3.1c). They live in a directory of their
// own below the secrets directory, and an account names its key with a ref that
// is not a file name there: a file somebody put into the secrets directory can
// neither be read, replaced nor deleted through one, whatever it is called.
//
// Each file says whose key it holds and for which endpoint it was typed, and
// both are checked whenever the key is read. Where the account came from (the
// API, the roster, the cache) does not matter: a key is sent to the brand and
// base URL it was given for, or to nobody.

const (
	// maxSecretBytes is far above any provider's key; more is a pasted file.
	maxSecretBytes = 4096
	// maxKeyFileBytes bounds what is read back; a record is well below it.
	maxKeyFileBytes = 16 << 10

	keyRefPrefix = "gateway-key:"
	keyDirName   = "gateway-keys"
)

var (
	// ErrBadSecret is a key that could not be one. The value is never in the text.
	ErrBadSecret = errors.New("API anahtarı geçersiz: boşluk, satır sonu ve ASCII dışı karakter içeremez, en çok 4096 karakter olabilir")
	// ErrKeyEndpoint: the kept key was typed for another brand, base URL or
	// account than the one asking for it. Nothing is sent.
	ErrKeyEndpoint = errors.New("kayıtlı API anahtarı hesabın şu anki markası ve taban URL'si için girilmemiş, gönderilmedi; hesabı düzenleyip anahtarı yeniden girin")
	// ErrForeignKeyFile: something the gateway did not write is in the way.
	ErrForeignKeyFile = errors.New("API anahtarının saklanacağı yerde Amadeus'un yazmadığı bir dosya var; üzerine yazılmadı")
	// ErrKeyStore is a failure to read or write the kept key.
	ErrKeyStore = errors.New("API anahtarı saklanamadı")
)

// keyRecord is the content of one key file. Digests, because the plain values
// are nobody's business there and are only ever compared.
type keyRecord struct {
	Account  string `json:"account"`
	Endpoint string `json:"endpoint"`
	Key      string `json:"key"`
}

func digest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

// SecretRefFor is the ref of the key the gateway keeps for account id. Derived
// from the id and never chosen by a caller. The backend derives it the same way
// to check the gateway's answer (testdata/gateway_key_refs.json holds both).
func SecretRefFor(id string) string { return keyRefPrefix + digest(id)[:32] }

func isKeyRef(ref string) bool { return strings.HasPrefix(ref, keyRefPrefix) }

func keyFileName(id string) string { return digest(id)[:32] + ".key" }

// endpoint is where a's key goes, as one comparable value: the brand and the
// base URL in effect, so that writing the default out, or a trailing slash, is
// the same endpoint.
func (a Account) endpoint() string {
	if p, ok := preset.Named(a.Brand); ok {
		return digest(p.Name, p.Endpoint(a.BaseURL))
	}
	return digest(strings.ToLower(a.Brand), strings.TrimRight(strings.TrimSpace(a.BaseURL), "/"))
}

// EndpointDigest is endpoint for callers outside the package: a value that
// changes when the account would send its requests somewhere else, and that
// names neither the URL nor anything in it. A native main chat pins it
// (H3.1f), so a conversation never quietly moves to another server.
func (a Account) EndpointDigest() string { return a.endpoint() }

// saveKey keeps key as a's, for a's endpoint, replacing the one before it. The
// file is complete or untouched. undo puts back what was there.
func saveKey(secretsDir string, a Account, key string) (undo func() error, err error) {
	key = strings.TrimSpace(key)
	if key == "" || len(key) > maxSecretBytes {
		return nil, ErrBadSecret
	}
	for i := 0; i < len(key); i++ {
		if key[i] <= ' ' || key[i] > '~' {
			return nil, ErrBadSecret
		}
	}
	dir, err := openKeyDir(secretsDir)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, keyFileName(a.ID))
	prior, rec, err := readKeyFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		prior = nil
	case err != nil:
		return nil, err
	case rec.Account != digest(a.ID):
		return nil, ErrForeignKeyFile
	}
	raw, err := json.Marshal(keyRecord{Account: digest(a.ID), Endpoint: a.endpoint(), Key: key})
	if err != nil {
		return nil, keyStoreError(err)
	}
	if err := replaceKeyFile(path, raw); err != nil {
		return nil, err
	}
	return func() error {
		if prior != nil {
			return replaceKeyFile(path, prior)
		}
		return removeKey(secretsDir, a.ID)
	}, nil
}

// loadKey reads the key kept for a; ErrKeyEndpoint when it is not a's to send.
func loadKey(secretsDir string, a Account) (string, error) {
	if a.SecretRef != SecretRefFor(a.ID) {
		return "", ErrKeyEndpoint
	}
	dir, err := keyDir(secretsDir)
	var rec keyRecord
	if err == nil {
		_, rec, err = readKeyFile(filepath.Join(dir, keyFileName(a.ID)))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return "", errors.New("kayıtlı API anahtarı bulunamadı; hesabı düzenleyip anahtarı yeniden girin")
	}
	if err != nil {
		return "", err
	}
	if rec.Account != digest(a.ID) || rec.Endpoint != a.endpoint() {
		return "", ErrKeyEndpoint
	}
	return rec.Key, nil
}

// removeKey deletes the key kept for account id. What the gateway did not
// write is left alone.
func removeKey(secretsDir, id string) error {
	dir, err := keyDir(secretsDir)
	if err != nil {
		return ignoreForeign(err)
	}
	path := filepath.Join(dir, keyFileName(id))
	_, rec, err := readKeyFile(path)
	if err != nil {
		return ignoreForeign(err)
	}
	if rec.Account != digest(id) {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return keyStoreError(err)
	}
	return nil
}

func ignoreForeign(err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrForeignKeyFile) {
		return nil
	}
	return err
}

// keyDir is the directory of the key files: a real one, not a link to another.
func keyDir(secretsDir string) (string, error) {
	if secretsDir == "" {
		return "", fs.ErrNotExist
	}
	dir := filepath.Join(secretsDir, keyDirName)
	info, err := os.Lstat(dir)
	if err != nil {
		return "", keyStoreError(err)
	}
	if !info.IsDir() {
		return "", ErrForeignKeyFile
	}
	return dir, nil
}

// openKeyDir is keyDir for writing: made when missing, closed to everybody else
// when it is not.
func openKeyDir(secretsDir string) (string, error) {
	if secretsDir == "" {
		return "", fmt.Errorf("%w: secrets dizini yapılandırılmamış", ErrKeyStore)
	}
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		return "", keyStoreError(err)
	}
	if err := os.Mkdir(filepath.Join(secretsDir, keyDirName), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", keyStoreError(err)
	}
	dir, err := keyDir(secretsDir)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err == nil && runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		err = os.Chmod(dir, 0o700)
	}
	if err != nil {
		return "", keyStoreError(err)
	}
	return dir, nil
}

// readKeyFile reads a key file the gateway wrote; ErrForeignKeyFile for
// anything else there, a symbolic link included.
func readKeyFile(path string) (raw []byte, rec keyRecord, err error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, rec, keyStoreError(err)
	}
	if !before.Mode().IsRegular() {
		return nil, rec, ErrForeignKeyFile
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, rec, keyStoreError(err)
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(before, opened) {
		return nil, rec, ErrForeignKeyFile
	}
	raw, err = io.ReadAll(io.LimitReader(f, maxKeyFileBytes+1))
	if err != nil {
		return nil, rec, keyStoreError(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(raw) > maxKeyFileBytes || dec.Decode(&rec) != nil || rec.Account == "" || rec.Endpoint == "" || rec.Key == "" {
		return nil, keyRecord{}, ErrForeignKeyFile
	}
	return raw, rec, nil
}

func replaceKeyFile(path string, raw []byte) error {
	// CreateTemp makes the file 0600.
	tmp, err := os.CreateTemp(filepath.Dir(path), "*.tmp")
	if err != nil {
		return keyStoreError(err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(raw)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return keyStoreError(err)
	}
	return nil
}

// keyStoreError leaves the path out: these texts reach answers and the log.
func keyStoreError(err error) error {
	var pathErr *fs.PathError
	var linkErr *os.LinkError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	} else if errors.As(err, &linkErr) {
		err = linkErr.Err
	}
	return fmt.Errorf("%w: %w", ErrKeyStore, err)
}
