package browser

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

// The logins the person had the browser remember (H9.1d): for each site they
// picked, its cookies and the entries of its local storage, the bots that may
// use them, and whether they want to be asked first. One file, encrypted with a
// key the key source keeps (the login keychain on macOS); no tool and no
// command of a bot reaches it.

const (
	loginsFile    = "logins.bin"
	loginKeyFile  = "logins.key"
	maxLogins     = 100
	maxLoginItems = 4000
	maxLoginBytes = 4 << 20 // of one site
)

// LoginFiles are the files of the remembered logins in the managed directory.
var LoginFiles = []string{loginsFile, loginKeyFile}

var (
	ErrNoLogin      = errors.New("bu sitenin kayıtlı girişi yok")
	ErrLoginsLocked = errors.New("kayıtlı girişler açılamadı (anahtarlık kilitli olabilir)")
	ErrTooMany      = errors.New("en çok 100 sitenin girişi hatırlanır")
	ErrWindow       = errors.New("önce açılan pencerede işini bitir ya da onu kapat")
	ErrNothing      = errors.New("bu sitede saklanacak bir giriş yok; önce giriş yap")
)

// Login is a remembered login as the person sees it: never its contents.
type Login struct {
	Site   string    `json:"site"`
	Ask    bool      `json:"ask"`
	Agents []string  `json:"agents"`
	Saved  time.Time `json:"saved_at"`
	Used   time.Time `json:"used_at,omitzero"`
}

type loginRecord struct {
	Login
	ID    string                     `json:"id"` // of this saving
	Items map[string]json.RawMessage `json:"items"`
}

type loginStore struct {
	dir string
	key func(create bool) ([]byte, error)

	mu     sync.Mutex
	loaded bool
	file   os.FileInfo // as last read or written; nil when there was none
	recs   map[string]*loginRecord
}

// siteOf is the site a host belongs to: what is registered under a public
// ending (a.b.co.uk is b.co.uk), or the host itself.
func siteOf(host string) string {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	if net.ParseIP(host) != nil {
		return host
	}
	if site, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return site
	}
	return host
}

func (l *loginStore) path() string { return filepath.Join(l.dir, loginsFile) }

// load runs under l.mu. A file that cannot be read stays as it is: nothing is
// written over it.
func (l *loginStore) load() error {
	now, err := os.Stat(l.path())
	if err != nil {
		now = nil
	}
	if l.loaded && sameFile(l.file, now) {
		return nil
	}
	l.loaded = false // another gateway on the same directory wrote it
	raw, err := os.ReadFile(l.path())
	if errors.Is(err, os.ErrNotExist) {
		l.recs, l.file, l.loaded = map[string]*loginRecord{}, nil, true
		return nil
	}
	if err != nil {
		return ErrLoginsLocked
	}
	seal, err := l.seal(false)
	if err != nil {
		return ErrLoginsLocked
	}
	if len(raw) < seal.NonceSize() {
		return ErrLoginsLocked
	}
	plain, err := seal.Open(nil, raw[:seal.NonceSize()], raw[seal.NonceSize():], []byte(loginsFile))
	if err != nil {
		return ErrLoginsLocked
	}
	var list []*loginRecord
	if json.Unmarshal(plain, &list) != nil {
		return ErrLoginsLocked
	}
	l.recs = map[string]*loginRecord{}
	for _, r := range list {
		if r != nil && r.Site != "" {
			l.recs[r.Site] = r
		}
	}
	l.file, l.loaded = now, true
	return nil
}

func sameFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
}

func (l *loginStore) seal(create bool) (cipher.AEAD, error) {
	key, err := l.key(create)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// save runs under l.mu.
func (l *loginStore) save() error {
	seal, err := l.seal(true)
	if err != nil {
		return ErrLoginsLocked
	}
	list := make([]*loginRecord, 0, len(l.recs))
	for _, r := range l.recs {
		list = append(list, r)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Site < list[j].Site })
	plain, err := json.Marshal(list)
	if err != nil {
		return err
	}
	nonce := make([]byte, seal.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	if err := writeWhole(l.path(), seal.Seal(nonce, nonce, plain, []byte(loginsFile))); err != nil {
		return err
	}
	l.file, _ = os.Stat(l.path())
	return nil
}

// writeWhole puts data in path's place at once, readable by the owner alone.
func writeWhole(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-") // 0600
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// change runs fn on the records and saves; what fails to be saved is not kept.
func (l *loginStore) change(fn func() error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.load(); err != nil {
		return err
	}
	before := map[string]*loginRecord{}
	for k, r := range l.recs {
		c := *r
		c.Agents, c.Items = slices.Clone(r.Agents), cloneItems(r.Items)
		before[k] = &c
	}
	err := fn()
	if err == nil {
		err = l.save()
	}
	if err != nil {
		l.recs = before
	}
	return err
}

func cloneItems(in map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (l *loginStore) list() ([]Login, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.load(); err != nil {
		return nil, err
	}
	out := []Login{}
	for _, r := range l.recs {
		one := r.Login
		one.Agents = slices.Clone(r.Agents)
		out = append(out, one)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Site < out[j].Site })
	return out, nil
}

// get is site's record without its contents; false when there is none (or the
// file does not open).
func (l *loginStore) get(site string) (Login, string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.load() != nil {
		return Login{}, "", false
	}
	r := l.recs[site]
	if r == nil {
		return Login{}, "", false
	}
	one := r.Login
	one.Agents = slices.Clone(r.Agents)
	return one, r.ID, true
}

// remember keeps items as site's login and lets agent use it. What the person
// chose for a site saved before stays.
func (l *loginStore) remember(site, agent string, items map[string]json.RawMessage) (id string, err error) {
	if len(items) == 0 {
		return "", ErrNothing
	}
	err = l.change(func() error {
		r := l.recs[site]
		if r == nil {
			if len(l.recs) >= maxLogins {
				return ErrTooMany
			}
			r = &loginRecord{Login: Login{Site: site, Ask: true, Agents: []string{}}}
			l.recs[site] = r
		}
		// Another saving: a page that has the one before writes nothing into it.
		r.ID = rand.Text()
		r.Items, r.Saved = cloneItems(items), time.Now().UTC().Truncate(time.Second)
		if !slices.Contains(r.Agents, agent) {
			r.Agents = append(r.Agents, agent)
		}
		id = r.ID
		return nil
	})
	return id, err
}

// set changes whether site's login asks first, and lets agent use it or no
// longer; nil and "" leave that.
func (l *loginStore) set(site string, ask *bool, agent string, allowed bool) error {
	return l.change(func() error {
		r := l.recs[site]
		if r == nil {
			return ErrNoLogin
		}
		if ask != nil {
			r.Ask = *ask
		}
		if agent != "" {
			r.Agents = slices.DeleteFunc(r.Agents, func(a string) bool { return a == agent })
			if allowed {
				r.Agents = append(r.Agents, agent)
			}
		}
		return nil
	})
}

func (l *loginStore) forget(site string) error {
	return l.change(func() error {
		if l.recs[site] == nil {
			return ErrNoLogin
		}
		delete(l.recs, site)
		return nil
	})
}

// take hands out site's login for agent; asked says the person let it.
func (l *loginStore) take(site, agent string, asked bool) (string, map[string]json.RawMessage, error) {
	var id string
	var items map[string]json.RawMessage
	err := l.change(func() error {
		r := l.recs[site]
		if r == nil || !slices.Contains(r.Agents, agent) {
			return ErrNoLogin
		}
		if r.Ask && !asked {
			return ErrNeedsAsk
		}
		r.Used = time.Now().UTC().Truncate(time.Second)
		id, items = r.ID, cloneItems(r.Items)
		return nil
	})
	return id, items, err
}

// merge puts what a page changed into the login it was given, id. Another chat
// may have changed other parts since: those stay.
func (l *loginStore) merge(site, id string, set map[string]json.RawMessage, gone []string) error {
	return l.change(func() error {
		r := l.recs[site]
		if r == nil || r.ID != id {
			return ErrNoLogin // forgotten since
		}
		for k, v := range set {
			r.Items[k] = v
		}
		for _, k := range gone {
			delete(r.Items, k)
		}
		if n := sizeOf(r.Items); len(r.Items) > maxLoginItems || n > maxLoginBytes {
			return fmt.Errorf("browser: %s: login too large (%d items, %d bytes)", site, len(r.Items), n)
		}
		return nil
	})
}

func sizeOf(items map[string]json.RawMessage) int {
	n := 0
	for k, v := range items {
		n += len(k) + len(v)
	}
	return n
}

// fileKey is the key source where there is no keychain: a file of its own
// beside the logins.
func fileKey(dir string) func(bool) ([]byte, error) {
	return func(create bool) ([]byte, error) {
		path := filepath.Join(dir, loginKeyFile)
		f, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) && create {
			key := make([]byte, 32)
			if _, err := rand.Read(key); err != nil {
				return nil, err
			}
			return key, writeWhole(path, key)
		}
		if err != nil {
			return nil, err
		}
		defer f.Close()
		key, err := io.ReadAll(io.LimitReader(f, 64))
		if err == nil && len(key) != 32 {
			err = errors.New("browser: bad login key")
		}
		return key, err
	}
}
