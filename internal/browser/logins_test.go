package browser

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestSiteOf(t *testing.T) {
	for in, want := range map[string]string{"Mail.Google.com": "google.com", "a.b.co.uk": "b.co.uk", "ali.github.io": "ali.github.io", "x.com.": "x.com", "x.com:8080": "x.com",
		"127.0.0.1:80": "127.0.0.1", "[::1]:80": "::1", "localhost": "localhost", "github.io": "github.io"} {
		if got := siteOf(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func items(kv ...string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for i := 0; i < len(kv); i += 2 {
		raw, _ := json.Marshal(kv[i+1])
		out[kv[i]] = raw
	}
	return out
}

func TestLoginStore(t *testing.T) {
	dir := t.TempDir()
	key := fileKey(dir)
	l := &loginStore{dir: dir, key: key}
	if list, err := l.list(); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	if _, err := os.Stat(filepath.Join(dir, loginKeyFile)); err == nil {
		t.Fatal("looking made a key")
	}
	if _, err := l.remember("a.com", "hera", nil); !errors.Is(err, ErrNothing) {
		t.Fatal(err)
	}
	id, err := l.remember("a.com", "hera", items("k", "cok-gizli-deger", "eski", "1"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range LoginFiles {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatal(name, info, err)
		}
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, loginsFile)); bytes.Contains(raw, []byte("gizli")) || bytes.Contains(raw, []byte("a.com")) {
		t.Fatal("the file can be read")
	}
	// Another process, and only the bot that may.
	l = &loginStore{dir: dir, key: key}
	if _, _, err := l.take("a.com", "zeus", true); !errors.Is(err, ErrNoLogin) {
		t.Fatal(err)
	}
	if _, _, err := l.take("a.com", "hera", false); !errors.Is(err, ErrNeedsAsk) {
		t.Fatal(err)
	}
	got, held, err := l.take("a.com", "hera", true)
	if err != nil || got != id || string(held["k"]) != `"cok-gizli-deger"` {
		t.Fatal(got, held, err)
	}
	if list, _ := l.list(); len(list) != 1 || !list[0].Ask || list[0].Used.IsZero() {
		t.Fatal(list)
	}
	// What was chosen stays when the login is saved again.
	no := false
	if err := l.set("a.com", &no, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := l.remember("a.com", "zeus", items("k", "2", "eski", "1")); err != nil {
		t.Fatal(err)
	}
	if one, _, _ := l.get("a.com"); one.Ask || !slices.Equal(one.Agents, []string{"hera", "zeus"}) {
		t.Fatal(one)
	}
	// A page with the saving before does not write over the new one.
	if err := l.merge("a.com", id, items("k", "eski"), nil); !errors.Is(err, ErrNoLogin) {
		t.Fatal(err)
	}
	_, id, _ = l.get("a.com")
	if err := l.merge("a.com", id, items("yeni", "3"), []string{"eski"}); err != nil {
		t.Fatal(err)
	}
	if _, held, _ := l.take("a.com", "hera", true); !reflect.DeepEqual(held, items("k", "2", "yeni", "3")) {
		t.Fatal(held)
	}
	// Another gateway on the directory: neither loses what the other did.
	other := &loginStore{dir: dir, key: key}
	if err := other.set("a.com", nil, "zeus", false); err != nil {
		t.Fatal(err)
	}
	if err := l.set("a.com", nil, "ares", true); err != nil {
		t.Fatal(err)
	}
	if one, _, _ := other.get("a.com"); !slices.Equal(one.Agents, []string{"hera", "ares"}) {
		t.Fatal(one)
	}
	// Forgotten: a page that still has it brings nothing back.
	if err := l.forget("a.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.remember("a.com", "hera", items("k", "9")); err != nil {
		t.Fatal(err)
	}
	if err := l.merge("a.com", id, items("k", "eski"), nil); !errors.Is(err, ErrNoLogin) {
		t.Fatal(err)
	}
	// A file that does not open is not written over; all can be forgotten.
	before, _ := os.ReadFile(filepath.Join(dir, loginsFile))
	shut := &loginStore{dir: dir, key: func(bool) ([]byte, error) { return bytes.Repeat([]byte("x"), 32), nil }}
	if _, err := shut.remember("b.com", "hera", items("k", "1")); !errors.Is(err, ErrLoginsLocked) {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, loginsFile)); !bytes.Equal(before, after) {
		t.Fatal("written over")
	}
	if err := shut.forgetAll(); err != nil {
		t.Fatal(err)
	}
	if list, err := shut.list(); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
}

func TestChangesOfALogin(t *testing.T) {
	a, b := itemKey("s", "https://a.com", "t"), itemKey("s", "https://b.a.com", "t")
	c, d := itemKey("c", "a.com", "/", "oturum", ""), itemKey("c", "a.com", "/", "eski", "")
	seen := digests(items(a, "1", b, "1", c, "1", d, "1"))
	set, gone := changes(seen, items(a, "2", c, "1"), "https://a.com")
	if !reflect.DeepEqual(set, items(a, "2")) || !slices.Equal(gone, []string{d}) {
		t.Fatal(set, gone) // the storage of the other origin is only not in sight
	}
}

func TestOffer(t *testing.T) {
	dir := t.TempDir()
	s := New(Config{Dir: dir, LoginKey: fileKey(dir)})
	defer s.Close()
	if _, err := s.logins.remember("a.com", "hera", items("k", "1")); err != nil {
		t.Fatal(err)
	}
	offer := func(want Offer) {
		t.Helper()
		if got := s.Offer("x", "https://mail.a.com/z"); got != want {
			t.Fatalf("%+v, want %+v", got, want)
		}
	}
	offer(Offer{}) // whose chat is it
	s.Bind("x", "zeus")
	offer(Offer{})
	s.Bind("x", "hera")
	offer(Offer{Site: "a.com", Ask: true})
	if got := s.Offer("x", "https://a.com.kotu.net/"); got != (Offer{}) {
		t.Fatal(got)
	}
	s.Decline("x", "a.com")
	offer(Offer{})
	s.chats["x"].declined["a.com"] = time.Now().Add(-time.Hour)
	offer(Offer{Site: "a.com", Ask: true})
	s.chats["x"].approved["a.com"] = true
	offer(Offer{Site: "a.com"})
	// Asking switched on again asks again; another bot in the chat too.
	yes, no := true, false
	if err := s.SetLogin("a.com", &yes, "", false); err != nil {
		t.Fatal(err)
	}
	offer(Offer{Site: "a.com", Ask: true})
	if err := s.SetLogin("a.com", &no, "", false); err != nil {
		t.Fatal(err)
	}
	offer(Offer{Site: "a.com"})
	// A page that has it is closed when the bot changes, may no longer, or the
	// login is forgotten.
	for say, end := range map[string]func(){
		"another bot": func() { s.Bind("x", "zeus") },
		"not allowed": func() { _ = s.SetLogin("a.com", nil, "hera", false) },
		"asks now":    func() { _ = s.SetLogin("a.com", &yes, "", false) },
		"forgotten":   func() { _ = s.ForgetLogin("a.com") },
	} {
		if _, err := s.logins.remember("a.com", "hera", items("k", "1")); err != nil {
			t.Fatal(err)
		}
		s.Bind("x", "hera")
		s.mu.Lock()
		s.pages["x"] = &page{br: &browserProc{}, lock: make(chan struct{}, 1), logins: map[string]*usedLogin{"a.com": {}}}
		s.mu.Unlock()
		offer(Offer{In: true})
		end()
		s.mu.Lock()
		open := s.pages["x"] != nil
		s.mu.Unlock()
		if open {
			t.Errorf("%s: the page stayed", say)
		}
	}
}

func TestDoing(t *testing.T) {
	for in, want := range map[string]bool{"https://a.com/logout": true, "https://a.com/account/sign-out?x=1": true, "https://a.com/x?action=delete&id=3": true, "https://a.com/mail/3/Delete": true, "https://a.com/?logout=1": true,
		"https://a.com/posts/3": false, "https://a.com/search?q=delete+file": false, "https://a.com/deleted-items-help": false, "https://a.com/siparislerim": false, "https://a.com/?utm=pay": false} {
		if got := Doing(in); got != want {
			t.Errorf("%s: %v", in, got)
		}
	}
}

func TestACookieOfOneHostStaysOne(t *testing.T) {
	p := cookie{Name: "__Host-x", Domain: "a.com", Path: "/", Secure: true, Session: true, Expires: -1}.param()
	if p["url"] != "https://a.com/" || p["domain"] != nil || p["expires"] != nil {
		t.Fatal(p)
	}
	if p := (cookie{Name: "x", Domain: ".a.com", Path: "/", Expires: 5}).param(); p["domain"] != ".a.com" || p["url"] != nil || p["expires"] != 5.0 {
		t.Fatal(p)
	}
}
