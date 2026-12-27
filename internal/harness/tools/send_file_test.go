//go:build unix

package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

// H7.3c-1: SendFileToUser - the read gate it goes through, what it never
// sends, the card, the bounds, and that a call sends all of its files or none.

type sendFixture struct {
	wd        *Workdir
	root      string // the session's working directory
	outside   string // a directory beside it, inside the allowed roots
	host      *FileHost
	now       time.Time
	mu        sync.Mutex
	stored    map[string]string // attachment id -> content
	names     []string
	released  []string
	published []FileDelivery
	cards     []string
	answer    bool
	publish   error
	storeFail int // the n-th store call (1-based) fails
	storeN    int
	onCard    func()
	snapshots int
	snaps     []*os.File
}

// closed is how many of the snapshots handed out are closed (their files are
// gone then: they have no name).
func (f *sendFixture) closed() int {
	n := 0
	for _, s := range f.snaps {
		if _, err := s.Stat(); errors.Is(err, os.ErrClosed) {
			n++
		}
	}
	return n
}

func newSendFixture(t *testing.T) *sendFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &sendFixture{root: filepath.Join(base, "work"), outside: filepath.Join(base, "other"), stored: map[string]string{},
		now: time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC), answer: true}
	for _, dir := range []string{f.root, f.outside} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if f.wd, err = NewWorkdir(f.root); err != nil {
		t.Fatal(err)
	}
	f.wd.ConfigurePathAccess([]string{base})
	f.host = &FileHost{
		SessionID: "s1", Limiter: &FileLimiter{}, Now: func() time.Time { return f.now },
		Classify: func(name string, file *os.File) error {
			if strings.HasSuffix(name, ".bin") {
				return errors.New("desteklenmeyen dosya türü")
			}
			return nil
		},
		Snapshot: func() (*os.File, error) {
			file, err := os.CreateTemp(base, "snap")
			if err != nil {
				return nil, err
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			f.snapshots++
			f.snaps = append(f.snaps, file)
			return file, os.Remove(file.Name())
		},
		Store: func(name string, body io.Reader) (SentFile, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.storeN++
			if f.storeN == f.storeFail {
				return SentFile{}, errors.New("disk dolu")
			}
			data, err := io.ReadAll(body)
			if err != nil {
				return SentFile{}, err
			}
			id := fmt.Sprintf("att%d", f.storeN)
			f.stored[id] = string(data)
			f.names = append(f.names, name)
			return SentFile{AttachmentID: id, Name: name, MIME: "text/plain", Size: int64(len(data))}, nil
		},
		Release: func(ids []string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.released = append(f.released, ids...)
			for _, id := range ids {
				delete(f.stored, id)
			}
		},
		Publish: func(_ context.Context, d FileDelivery) error {
			if f.publish != nil {
				return f.publish
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			f.published = append(f.published, d)
			return nil
		},
		Confirm: func(_ context.Context, _ Call, summary string) (bool, string) {
			f.mu.Lock()
			f.cards = append(f.cards, summary)
			f.mu.Unlock()
			if f.onCard != nil {
				f.onCard()
			}
			return f.answer, "permission_denied: kullanıcı bu çağrıyı reddetti"
		},
	}
	return f
}

func (f *sendFixture) write(t *testing.T, path, content string) string {
	t.Helper()
	if !filepath.IsAbs(path) {
		path = filepath.Join(f.root, path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func (f *sendFixture) tool() *sendFileTool { return NewSendFileToUser(f.wd, f.host).(*sendFileTool) }

func sendInput(caption string, paths ...string) json.RawMessage {
	in := map[string]any{"paths": paths}
	if caption != "" {
		in["caption"] = caption
	}
	data, _ := json.Marshal(in)
	return data
}

func (f *sendFixture) send(paths ...string) Result {
	return f.tool().Execute(context.Background(), sendInput("", paths...))
}

// nothing checks that a refused call left nothing behind.
func (f *sendFixture) nothing(t *testing.T, res Result) {
	t.Helper()
	if !res.IsError {
		t.Fatalf("sent: %+v", res)
	}
	if len(f.published) != 0 || len(f.stored) != 0 {
		t.Fatalf("refused (%s) but published %d, stored %d", res.Output, len(f.published), len(f.stored))
	}
}

func TestSendFileInsideTheRoot(t *testing.T) {
	f := newSendFixture(t)
	f.write(t, "out/rapor.md", "# Rapor\n")
	f.write(t, "b.txt", "iki")
	res := f.tool().Execute(context.Background(), sendInput("Haftalık\nrapor", "out/rapor.md", filepath.Join(f.root, "b.txt")))
	if res.IsError {
		t.Fatal(res.Output)
	}
	var out struct {
		Delivered bool `json:"delivered"`
		Files     []struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
		} `json:"files"`
	}
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Delivered || len(out.Files) != 2 || out.Files[0].Name != "rapor.md" || out.Files[0].Size != 8 || out.Files[1].Name != "b.txt" {
		t.Fatalf("result %s", res.Output)
	}
	if strings.Contains(res.Output, "att1") {
		t.Fatalf("the model got an attachment id: %s", res.Output)
	}
	if len(f.cards) != 0 {
		t.Fatalf("cards %v", f.cards)
	}
	if len(f.published) != 1 {
		t.Fatalf("published %d", len(f.published))
	}
	d := f.published[0]
	if !strings.HasPrefix(d.ID, "fil_") || d.Caption != "Haftalık rapor" || !d.At.Equal(f.now) || len(d.Files) != 2 || f.stored[d.Files[0].AttachmentID] != "# Rapor\n" {
		t.Fatalf("delivery %+v", d)
	}
}

// Nothing Read refuses goes out, and nothing on the never list does, whoever
// would approve it: no card either.
func TestSendFileNeverSends(t *testing.T) {
	for _, tc := range []struct {
		name string
		path func(t *testing.T, f *sendFixture) string
		want string
	}{
		{"private key directory", func(t *testing.T, f *sendFixture) string { f.write(t, ".ssh/config", "x"); return ".ssh/config" }, "gizli dosya"},
		{"private key", func(t *testing.T, f *sendFixture) string { f.write(t, "id_ed25519", "x"); return "id_ed25519" }, "gizli dosya"},
		{"secrets directory", func(t *testing.T, f *sendFixture) string { f.write(t, ".secrets/a.txt", "x"); return ".secrets/a.txt" }, "gizli dosya"},
		{"symlink to a secret", func(t *testing.T, f *sendFixture) string {
			target := f.write(t, ".ssh/config", "x")
			if err := os.Symlink(target, filepath.Join(f.root, "notlar.txt")); err != nil {
				t.Fatal(err)
			}
			return "notlar.txt"
		}, "sembolik bağlantı"},
		{"symlink out of the root", func(t *testing.T, f *sendFixture) string {
			target := f.write(t, filepath.Join(f.outside, "a.txt"), "x")
			if err := os.Symlink(target, filepath.Join(f.root, "a.txt")); err != nil {
				t.Fatal(err)
			}
			return "a.txt"
		}, "sembolik bağlantı"},
		{"dotdot to a secret", func(t *testing.T, f *sendFixture) string {
			f.write(t, filepath.Join(f.outside, ".ssh", "config"), "x")
			return "../other/.ssh/config"
		}, "gizli dosya"},
		{"credentials outside", func(t *testing.T, f *sendFixture) string {
			return f.write(t, filepath.Join(f.outside, "credentials.json"), "{}")
		}, "gizli dosya"},
		{"outside the allowed roots", func(t *testing.T, f *sendFixture) string {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			return f.write(t, filepath.Join(dir, "a.txt"), "x")
		}, ""},
		{"env", func(t *testing.T, f *sendFixture) string { f.write(t, ".env", "A=1"); return ".env" }, "ortam dosyası"},
		{"env variant", func(t *testing.T, f *sendFixture) string {
			f.write(t, "api/.env.production", "A=1")
			return "api/.env.production"
		}, "ortam dosyası"},
		{"env letter case", func(t *testing.T, f *sendFixture) string { f.write(t, ".ENV.Local", "A=1"); return ".ENV.Local" }, "ortam dosyası"},
		{"env missing reads the same", func(_ *testing.T, _ *sendFixture) string { return ".env" }, "ortam dosyası"},
		{"symlink to env", func(t *testing.T, f *sendFixture) string {
			target := f.write(t, ".env", "A=1")
			if err := os.Symlink(target, filepath.Join(f.root, "ayar.txt")); err != nil {
				t.Fatal(err)
			}
			return "ayar.txt"
		}, "sembolik bağlantı"},
		{"env outside", func(t *testing.T, f *sendFixture) string { return f.write(t, filepath.Join(f.outside, ".env"), "A=1") }, ""},
		{"directory", func(t *testing.T, f *sendFixture) string { f.write(t, "dir/a.txt", "x"); return "dir" }, "dizin"},
		{"empty", func(t *testing.T, f *sendFixture) string { f.write(t, "bos.txt", ""); return "bos.txt" }, "boş"},
		{"type", func(t *testing.T, f *sendFixture) string { f.write(t, "a.bin", "x"); return "a.bin" }, "bu tür gönderilemez"},
		{"missing", func(_ *testing.T, _ *sendFixture) string { return "yok.txt" }, "bulunamadı"},
		{"fifo", func(t *testing.T, f *sendFixture) string {
			if err := syscall.Mkfifo(filepath.Join(f.root, "boru.txt"), 0o600); err != nil {
				t.Skip(err)
			}
			return "boru.txt"
		}, "düzenli bir dosya değil"},
		{"socket", func(t *testing.T, f *sendFixture) string {
			// A unix socket path is at most ~104 bytes: a short directory.
			dir, err := os.MkdirTemp("/tmp", "sf")
			if err != nil {
				t.Skip(err)
			}
			t.Cleanup(func() { os.RemoveAll(dir) })
			if f.wd, err = NewWorkdir(dir); err != nil {
				t.Fatal(err)
			}
			l, err := net.Listen("unix", filepath.Join(dir, "s.txt"))
			if err != nil {
				t.Skip(err)
			}
			t.Cleanup(func() { l.Close() })
			return "s.txt"
		}, "düzenli bir dosya değil"},
		{"device", func(_ *testing.T, _ *sendFixture) string { return "/dev/null" }, ""},
		{"blank", func(_ *testing.T, _ *sendFixture) string { return "  " }, "invalid_input"},
		{"nul byte", func(_ *testing.T, _ *sendFixture) string { return "a\x00.txt" }, "invalid_input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSendFixture(t)
			path := tc.path(t, f)
			res := f.send(path)
			f.nothing(t, res)
			if len(f.cards) != 0 {
				t.Fatalf("a card was opened: %v", f.cards)
			}
			if !strings.Contains(res.Output, tc.want) {
				t.Fatalf("output %q, want %q in it", res.Output, tc.want)
			}
		})
	}
}

// What Read itself says of a path is never looser than this tool: every path
// Read refuses is refused here.
func TestSendFileRefusesWhatReadRefuses(t *testing.T) {
	f := newSendFixture(t)
	f.write(t, ".ssh/config", "x")
	f.write(t, "a/.secrets/b.txt", "x")
	f.write(t, "id_rsa", "x")
	secret := filepath.Join(f.root, ".ssh", "config")
	for link, target := range map[string]string{"l1.txt": secret, "l2": filepath.Join(f.root, "a", ".secrets")} {
		if err := os.Symlink(target, filepath.Join(f.root, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{".ssh/config", "a/.secrets/b.txt", "id_rsa", "l1.txt", "l2/b.txt", "../work/.ssh/config", "yok.txt", "/etc/hosts"} {
		in, _ := json.Marshal(map[string]any{"path": path})
		if res := NewReadFile(f.wd).Execute(context.Background(), in); !res.IsError {
			t.Fatalf("Read let %s through: the case is wrong", path)
		}
		f.nothing(t, f.send(path))
	}
}

func TestSendFileEnvTemplatesGo(t *testing.T) {
	f := newSendFixture(t)
	f.write(t, ".env.example", "A=\n")
	if res := f.send(".env.example"); res.IsError {
		t.Fatal(res.Output)
	}
}

func TestSendFileTooBig(t *testing.T) {
	f := newSendFixture(t)
	path := f.write(t, "buyuk.txt", "x")
	if err := os.Truncate(path, SendFileMaxBytes+1); err != nil {
		t.Fatal(err)
	}
	res := f.send("buyuk.txt")
	f.nothing(t, res)
	if !strings.Contains(res.Output, "20 MB") {
		t.Fatal(res.Output)
	}
	if err := os.Truncate(path, SendFileMaxBytes); err != nil {
		t.Fatal(err)
	}
	if res := f.send("buyuk.txt"); res.IsError {
		t.Fatalf("exactly the bound: %s", res.Output)
	}
}

// A file outside the working directory: one card a call, every time, with the
// full path; refused without a person to ask.
func TestSendFileOutsideTheRootAsks(t *testing.T) {
	f := newSendFixture(t)
	a := f.write(t, filepath.Join(f.outside, "a.txt"), strings.Repeat("a", 2048))
	b := f.write(t, filepath.Join(f.outside, "b.txt"), "bb")
	f.write(t, "ic.txt", "iç")
	for i := 1; i <= 2; i++ {
		if res := f.send(a, "ic.txt", "../other/b.txt"); res.IsError {
			t.Fatal(res.Output)
		}
		if len(f.cards) != i {
			t.Fatalf("cards after send %d: %v", i, f.cards)
		}
	}
	card := f.cards[0]
	for _, want := range []string{a + " (boyut bilinmiyor)", b + " (boyut bilinmiyor)"} {
		if !strings.Contains(card, want) {
			t.Fatalf("card %q lacks %q", card, want)
		}
	}
	if strings.Contains(card, "ic.txt") {
		t.Fatalf("the card lists a file that needs none: %q", card)
	}

	// Refused: nothing goes, the ones inside included.
	f = newSendFixture(t)
	a = f.write(t, filepath.Join(f.outside, "a.txt"), "a")
	f.write(t, "ic.txt", "iç")
	f.answer = false
	res := f.send("ic.txt", a)
	f.nothing(t, res)
	if !strings.Contains(res.Output, "reddetti") {
		t.Fatal(res.Output)
	}

	// Nobody to ask: refused before anything is said of the file.
	f.host.Confirm = nil
	there, missing := f.send(a), f.send(filepath.Join(f.outside, "yok.txt"))
	f.nothing(t, there)
	f.nothing(t, missing)
	if strings.ReplaceAll(there.Output, "a.txt", "yok.txt") != missing.Output {
		t.Fatalf("existence shows: %q / %q", there.Output, missing.Output)
	}
}

// A file that needs the person's word - a Read ask rule, outside the working
// directory, a name that looks like a secret's - is not looked at before the
// card: with nobody to ask, the refusal is the same whether it is there or
// not; with a person, the card opens for either, and only its answer is
// followed by what is wrong with the path.
func TestSendFileAsksBeforeLooking(t *testing.T) {
	for _, kind := range []string{"rule", "outside", "secret name"} {
		t.Run(kind, func(t *testing.T) {
			f := newSendFixture(t)
			dir, leaf := f.root, func(s string) string { return s }
			switch kind {
			case "rule":
				// The path policy, whose answer differs with what is there, is not
				// asked before the card either.
				f.host.CheckRead = func(_ Call, path string, look bool) ReadVerdict {
					if look && len(f.cards) == 0 {
						t.Errorf("%s: the path policy was asked", path)
					}
					return ReadVerdict{Ask: "kural x: sor"}
				}
			case "outside":
				dir = filepath.Join(f.outside, "x")
			case "secret name":
				leaf = func(s string) string { return "credentials-" + s }
			}
			must(t, os.MkdirAll(dir, 0o755))
			path := func(s string) string {
				if kind == "rule" {
					return leaf(s)
				}
				return filepath.Join(dir, leaf(s))
			}
			f.write(t, filepath.Join(dir, leaf("var.txt")), "var")
			f.write(t, filepath.Join(dir, leaf("bos.txt")), "")
			f.write(t, filepath.Join(dir, leaf("tur.bin")), "x")
			must(t, os.Mkdir(filepath.Join(dir, leaf("klasor")), 0o755))
			must(t, os.Symlink(filepath.Join(dir, leaf("var.txt")), filepath.Join(dir, leaf("link.txt"))))
			want := map[string]string{"var.txt": "", "yok.txt": "bulunamadı", "bos.txt": "boş", "tur.bin": "bu tür", "klasor": "dizin", "link.txt": "sembolik bağlantı"}

			confirm := f.host.Confirm
			f.host.Confirm = nil
			first := ""
			for s := range want {
				res := f.send(path(s))
				f.nothing(t, res)
				text := strings.ReplaceAll(res.Output, leaf(s), "P")
				if first == "" {
					first = text
				}
				if text != first || !strings.Contains(text, "soracak kimse yok") {
					t.Fatalf("%s: %q, want %q", s, text, first)
				}
			}

			f.host.Confirm = confirm
			for s, reason := range want {
				f.cards, f.published, f.stored = nil, nil, map[string]string{}
				looked := false
				tool := f.tool()
				tool.afterCheck = func(string) { looked = true }
				f.onCard = func() {
					if looked || f.snapshots != f.closed() {
						t.Errorf("%s: looked at before the card", s)
					}
				}
				f.answer = false
				f.nothing(t, tool.Execute(context.Background(), sendInput("", path(s))))
				f.answer = true
				res := tool.Execute(context.Background(), sendInput("", path(s)))
				if len(f.cards) != 2 || !strings.Contains(f.cards[0], filepath.Join(dir, leaf(s))+" (boyut bilinmiyor)") {
					t.Fatalf("%s: cards %q", s, f.cards)
				}
				if reason == "" {
					if res.IsError || len(f.published) != 1 {
						t.Fatalf("%s: %+v", s, res)
					}
					continue
				}
				f.nothing(t, res)
				if !strings.Contains(res.Output, reason) {
					t.Fatalf("%s: %q, want %q in it", s, res.Output, reason)
				}
			}
		})
	}
}

// A call mixing files: the ones Read would give freely are checked before the
// card, so what is wrong with them opens none; the files go in the order given.
func TestSendFileFreeFilesAreCheckedBeforeTheCard(t *testing.T) {
	f := newSendFixture(t)
	a := f.write(t, filepath.Join(f.outside, "a.txt"), "a")
	f.write(t, "ic.txt", "iç")
	res := f.send(a, "yok.txt")
	f.nothing(t, res)
	if !strings.Contains(res.Output, "yok.txt") || len(f.cards) != 0 {
		t.Fatalf("%s, cards %v", res.Output, f.cards)
	}
	if res := f.send(a, "ic.txt"); res.IsError || len(f.cards) != 1 || f.published[0].Files[0].Name != "a.txt" || f.published[0].Files[1].Name != "ic.txt" {
		t.Fatalf("%+v, cards %v, published %+v", res, f.cards, f.published)
	}
	// The same file twice, one needing a card by its spelling: no card.
	f.cards = nil
	if res := f.send(a, f.outside+"/./a.txt"); !res.IsError || !strings.Contains(res.Output, "birden çok") || len(f.cards) != 0 {
		t.Fatalf("%+v, cards %v", res, f.cards)
	}
}

// A name that looks like a secret's: one card every time.
func TestSendFileSecretLookingNamesAsk(t *testing.T) {
	for _, name := range []string{"credentials", "credentials.json", "Credentials-prod.txt", "secrets.yaml", "secret.txt", "SECRET.TXT", "sunucu.pem", "x.key", "x.p12",
		"x.pfx", "x.keystore", "x.jks", "id_rsa.pub", "id_ed25519.pub", "id_ecdsa_is.pub", ".npmrc", ".netrc", ".pypirc", "kasa.kdbx", "token.json", "tokens-x.json",
		"service-account.json", "Service-Account-1.JSON", "secret.txt.", "ſecret.txt",
		// A secret's extension anywhere in the name, not only at its end.
		"a.pem.txt", "key.pem.txt", "server.key.bak", "id_rsa.pub.txt", "yedek.P12.2026.zip", "x.kdbx .txt", ".pem",
		"secrets", ".ssh", ".aws", ".gnupg", ".kube"} {
		if !sendSecretName(name) {
			t.Errorf("%s does not look like a secret", name)
		}
	}
	for _, name := range []string{"rapor.md", "secretary.txt", "tokenizer.go", "token.txt", "keynote.txt", "key.txt", "pem.md", "a.keys.txt", "kimlik.json", "npmrc", "id_card.png"} {
		if sendSecretName(name) {
			t.Errorf("%s looks like a secret", name)
		}
	}

	f := newSendFixture(t)
	f.write(t, "conf/token.json", "{}")
	for i := 1; i <= 2; i++ {
		if res := f.send("conf/token.json"); res.IsError || len(f.cards) != i || !strings.Contains(f.cards[i-1], "gizli bilgi içerebilecek dosya") {
			t.Fatalf("send %d: %+v, cards %v", i, res, f.cards)
		}
	}
	// An environment file is refused without a card, as before.
	f = newSendFixture(t)
	f.write(t, ".env", "A=1")
	f.nothing(t, f.send(".env"))
	if len(f.cards) != 0 {
		t.Fatalf("cards %v", f.cards)
	}
}

// What goes is the bytes that were read once and classified: the source
// written over in place afterwards, its length and time kept, changes nothing.
func TestSendFileSendsTheBytesItChecked(t *testing.T) {
	for _, when := range []string{"classified", "card", "stored"} {
		t.Run(when, func(t *testing.T) {
			f := newSendFixture(t)
			// A private key's header: the card is opened after the reading.
			const was, now = "-----BEGIN PRIVATE " + "KEY-----\ndenetlenen", "-----BEGIN PRIVATE " + "KEY-----\ndegistirik"
			source := f.write(t, "a.txt", was)
			overwrite := func() {
				info, err := os.Stat(source)
				must(t, err)
				must(t, os.WriteFile(source, []byte(now), 0o644))
				must(t, os.Chtimes(source, info.ModTime(), info.ModTime()))
			}
			switch when {
			case "classified":
				f.host.Classify = func(_ string, file *os.File) error {
					data, err := io.ReadAll(file)
					if err != nil || string(data) != was {
						t.Errorf("classified %q (%v)", data, err)
					}
					overwrite()
					return nil
				}
			case "card":
				f.onCard = overwrite
			case "stored":
				store := f.host.Store
				f.host.Store = func(name string, body io.Reader) (SentFile, error) {
					head := make([]byte, 3)
					if _, err := io.ReadFull(body, head); err != nil {
						return SentFile{}, err
					}
					overwrite()
					return store(name, io.MultiReader(bytes.NewReader(head), body))
				}
			}
			if res := f.send("a.txt"); res.IsError {
				t.Fatal(res.Output)
			}
			if got := f.stored["att1"]; got != was {
				t.Fatalf("sent %q", got)
			}
			if f.snapshots != 1 || f.closed() != 1 || len(f.cards) != 1 {
				t.Fatalf("snapshots %d, closed %d", f.snapshots, f.closed())
			}
		})
	}
}

// The reading is bounded, whatever the size was when the file was opened; a
// refused call leaves no snapshot open.
func TestSendFileGrowsWhileItIsRead(t *testing.T) {
	f := newSendFixture(t)
	f.write(t, "ilk.txt", "ilk")
	path := f.write(t, "a.txt", "a")
	tool := f.tool()
	tool.afterOpen = func(real string) {
		if real == path {
			must(t, os.Truncate(real, SendFileMaxBytes+1))
		}
	}
	res := tool.Execute(context.Background(), sendInput("", "ilk.txt", "a.txt"))
	f.nothing(t, res)
	if !strings.Contains(res.Output, "20 MB") {
		t.Fatal(res.Output)
	}
	if f.snapshots != 2 || f.closed() != 2 {
		t.Fatalf("snapshots %d, closed %d", f.snapshots, f.closed())
	}
}

// A root opened to the session (a person's folder approval) is still outside:
// the card comes all the same.
func TestSendFileGrantedRootStillAsks(t *testing.T) {
	f := newSendFixture(t)
	a := f.write(t, filepath.Join(f.outside, "a.txt"), "a")
	if err := f.wd.GrantRoot(f.outside, false); err != nil {
		t.Fatal(err)
	}
	if res := f.send(a); res.IsError || len(f.cards) != 1 {
		t.Fatalf("%+v, cards %v", res, f.cards)
	}
}

// The gate's rules for reading (the person's Read rules): a refusal is the
// answer, an ask rule opens the card for a file inside the root too.
func TestSendFileFollowsTheReadRules(t *testing.T) {
	f := newSendFixture(t)
	f.write(t, "a.txt", "a")
	refused := Fail(ClassDenied, "izin kuralı reddediyor")
	// A deny rule and the path policy; a deny rule beats the card a name needs.
	f.write(t, "secret.txt", "a")
	for path, v := range map[string]ReadVerdict{"a.txt": {Denied: &refused}, "./a.txt": {Blocked: &refused}, "secret.txt": {Denied: &refused}} {
		f.host.CheckRead = func(_ Call, _ string, look bool) ReadVerdict {
			if !look {
				return ReadVerdict{Denied: v.Denied}
			}
			return v
		}
		res := f.send(path)
		f.nothing(t, res)
		if res.Output != refused.Output || len(f.cards) != 0 {
			t.Fatalf("%s: %s, cards %v", path, res.Output, f.cards)
		}
	}
	f.host.CheckRead = func(Call, string, bool) ReadVerdict { return ReadVerdict{Ask: "kural x: sor"} }
	if res := f.send("a.txt"); res.IsError {
		t.Fatal(res.Output)
	}
	if len(f.cards) != 1 || !strings.Contains(f.cards[0], "kural x: sor") || !strings.Contains(f.cards[0], filepath.Join(f.root, "a.txt")) {
		t.Fatalf("cards %v", f.cards)
	}
	f.host.Confirm = nil
	if res := f.send("a.txt"); !res.IsError {
		t.Fatal("sent without asking")
	}

	// The path policy is asked about the real path, before the card and after.
	f = newSendFixture(t)
	for _, name := range []string{"a.txt", "secret.txt"} {
		target := f.write(t, "gercek/"+name, "x")
		if name == "a.txt" {
			must(t, os.Symlink(filepath.Dir(target), filepath.Join(f.root, "bag")))
		}
		f.host.CheckRead = func(_ Call, path string, look bool) ReadVerdict {
			if look && path == target {
				return ReadVerdict{Blocked: &refused}
			}
			return ReadVerdict{}
		}
		res := f.send("bag/" + name)
		f.nothing(t, res)
		if res.Output != refused.Output {
			t.Fatalf("%s: %s", name, res.Output)
		}
	}
}

// The path is changed after it was checked (a directory on it or the file
// itself becomes a link to something else): nothing goes out.
func TestSendFileSwappedAfterTheCheck(t *testing.T) {
	for _, stage := range []string{"checked", "opened"} {
		for _, what := range []string{"file", "directory"} {
			t.Run(stage+" "+what, func(t *testing.T) {
				f := newSendFixture(t)
				f.write(t, "d/a.txt", "açık")
				secret := f.write(t, filepath.Join(f.outside, "a.txt"), "GİZLİ")
				tool := f.tool()
				swap := func(string) {
					dir := filepath.Join(f.root, "d")
					if what == "file" {
						must(t, os.Remove(filepath.Join(dir, "a.txt")))
						must(t, os.Symlink(secret, filepath.Join(dir, "a.txt")))
						return
					}
					must(t, os.Rename(dir, filepath.Join(f.root, "eski")))
					must(t, os.Symlink(f.outside, dir))
				}
				if stage == "checked" {
					tool.afterCheck = swap
				} else {
					tool.afterOpen = swap
				}
				f.nothing(t, tool.Execute(context.Background(), sendInput("", "d/a.txt")))
			})
		}
	}
}

// While the card is open the path, or a directory on it, is pointed elsewhere:
// nothing goes, since the card named another file. The person approved the
// path: what it holds when they answer is what goes.
func TestSendFileChangedWhileTheCardIsOpen(t *testing.T) {
	for what, want := range map[string]string{"file": "sembolik bağlantı", "directory": "değişti"} {
		f := newSendFixture(t)
		a := f.write(t, filepath.Join(f.outside, "d", "a.txt"), "onaylanan")
		secret := f.write(t, filepath.Join(f.outside, "e", "a.txt"), "başka bir şey")
		f.onCard = func() {
			if what == "file" {
				must(t, os.Remove(a))
				must(t, os.Symlink(secret, a))
				return
			}
			must(t, os.RemoveAll(filepath.Dir(a)))
			must(t, os.Symlink(filepath.Dir(secret), filepath.Dir(a)))
		}
		res := f.send(a)
		f.nothing(t, res)
		if !strings.Contains(res.Output, want) {
			t.Fatalf("%s: %s", what, res.Output)
		}
	}

	f := newSendFixture(t)
	a := f.write(t, filepath.Join(f.outside, "a.txt"), "eski")
	f.onCard = func() { f.write(t, a, "onay anındaki içerik") }
	if res := f.send(a); res.IsError || f.stored["att1"] != "onay anındaki içerik" {
		t.Fatalf("%+v, stored %v", res, f.stored)
	}
}

// One path refused, or one copy failed, or the turn gone: no file is sent and
// the bounds are as they were.
func TestSendFileAllOrNothing(t *testing.T) {
	f := newSendFixture(t)
	f.write(t, "a.txt", "a")
	f.write(t, "b.txt", "b")
	res := f.send("a.txt", "yok.txt", "b.txt")
	f.nothing(t, res)
	if !strings.Contains(res.Output, "yok.txt") || f.storeN != 0 {
		t.Fatalf("%q, stores %d", res.Output, f.storeN)
	}
	f.storeFail = 2
	tool := f.tool()
	for i := 0; i < SendFileTurnMax; i++ {
		f.storeN = 0
		f.nothing(t, tool.Execute(context.Background(), sendInput("", "a.txt", "b.txt")))
	}
	if len(f.released) != SendFileTurnMax {
		t.Fatalf("released %v", f.released)
	}
	f.storeFail, f.publish = 0, errors.New("tur bitti")
	f.nothing(t, tool.Execute(context.Background(), sendInput("", "a.txt", "b.txt")))
	f.publish = nil
	if res := tool.Execute(context.Background(), sendInput("", "a.txt", "b.txt")); res.IsError {
		t.Fatalf("the failed calls counted: %s", res.Output)
	}
	if f.host.Limiter.size() != 1 {
		t.Fatal("session count")
	}
}

func TestSendFileInput(t *testing.T) {
	f := newSendFixture(t)
	f.write(t, "a.txt", "a")
	must(t, os.Link(filepath.Join(f.root, "a.txt"), filepath.Join(f.root, "l.txt")))
	must(t, os.Symlink(f.root, filepath.Join(f.root, "kendisi")))
	for name, in := range map[string]string{
		"none":        `{}`,
		"empty":       `{"paths":[]}`,
		"six":         `{"paths":["1","2","3","4","5","6"]}`,
		"not list":    `{"paths":"a.txt"}`,
		"unknown":     `{"paths":["a.txt"],"to":"x"}`,
		"twice":       `{"paths":["a.txt","./a.txt"]}`,
		"twice link":  `{"paths":["a.txt","l.txt"]}`,
		"twice dir":   `{"paths":["a.txt","kendisi/a.txt"]}`,
		"caption":     `{"paths":["a.txt"],"caption":"` + strings.Repeat("ş", 201) + `"}`,
		"input bound": `{"paths":["a.txt"],"caption":"` + strings.Repeat(" ", SendFileInputMaxBytes) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			res := f.tool().Execute(context.Background(), json.RawMessage(in))
			f.nothing(t, res)
			if !strings.HasPrefix(res.Output, ClassInvalidInput) {
				t.Fatal(res.Output)
			}
		})
	}
	if res := f.tool().Execute(context.Background(), json.RawMessage(`{"paths":["a.txt"],"caption":"`+strings.Repeat("ş", 200)+`"}`)); res.IsError {
		t.Fatal(res.Output)
	}
	if res := NewSendFileToUser(nil, nil).Execute(context.Background(), sendInput("", "a.txt")); !res.IsError {
		t.Fatal("sent with no host")
	}
}

// Ten files a turn; thirty files and 100 MB an hour of a session, whatever
// the turn; over a bound no card is opened.
func TestSendFileBounds(t *testing.T) {
	f := newSendFixture(t)
	for i := 0; i < 6; i++ {
		f.write(t, fmt.Sprintf("%d.txt", i), "x")
	}
	five := []string{"0.txt", "1.txt", "2.txt", "3.txt", "4.txt"}
	turn := f.tool()
	run := func(tool *sendFileTool, paths ...string) Result {
		return tool.Execute(context.Background(), sendInput("", paths...))
	}
	for i := 0; i < 2; i++ {
		if res := run(turn, five...); res.IsError {
			t.Fatal(res.Output)
		}
	}
	if res := run(turn, "5.txt"); !res.IsError || !strings.Contains(res.Output, "bu turda") {
		t.Fatalf("eleventh of the turn: %+v", res)
	}
	for i := 0; i < 4; i++ {
		if res := f.send(five...); res.IsError {
			t.Fatal(res.Output)
		}
	}
	outside := f.write(t, filepath.Join(f.outside, "a.txt"), "x")
	if res := f.send(outside); !res.IsError || !strings.Contains(res.Output, "son bir saatte") || len(f.cards) != 0 {
		t.Fatalf("the 31st of the hour: %+v, cards %v", res, f.cards)
	}
	f.host.SessionID = "s2"
	if res := f.send("5.txt"); res.IsError {
		t.Fatalf("another chat: %s", res.Output)
	}
	f.host.SessionID = "s1"
	f.now = f.now.Add(time.Hour)
	if res := f.send("5.txt"); res.IsError {
		t.Fatalf("an hour later: %s", res.Output)
	}
}

func TestSendFileHourBytes(t *testing.T) {
	f := newSendFixture(t)
	f.host.Store = func(name string, body io.Reader) (SentFile, error) {
		n, err := io.Copy(io.Discard, body)
		return SentFile{AttachmentID: "x", Name: name, Size: n}, err
	}
	for i := 0; i < 5; i++ {
		must(t, os.Truncate(f.write(t, fmt.Sprintf("%d.txt", i), "x"), SendFileMaxBytes))
	}
	f.write(t, "k.txt", "x")
	if res := f.send("0.txt", "1.txt", "2.txt", "3.txt", "4.txt"); res.IsError {
		t.Fatal(res.Output)
	}
	if res := f.send("k.txt"); !res.IsError || !strings.Contains(res.Output, "100 MB") {
		t.Fatalf("over 100 MB: %+v", res)
	}
	f.now = f.now.Add(time.Hour)
	if res := f.send("k.txt"); res.IsError {
		t.Fatal(res.Output)
	}
}

// Two calls at once (the bridge) cannot pass a bound together.
func TestSendFileBoundsUnderConcurrentCalls(t *testing.T) {
	f := newSendFixture(t)
	f.write(t, "a.txt", "x")
	tool := f.tool()
	var wg sync.WaitGroup
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); tool.Execute(context.Background(), sendInput("", "a.txt")) }()
	}
	wg.Wait()
	if len(f.published) != SendFileTurnMax {
		t.Fatalf("published %d", len(f.published))
	}
}

// Full of sessions whose hour is not over, the limiter takes no new one
// rather than let one go: a session cannot get its hour back by others
// filling the table. One whose hour is over makes room.
func TestFileLimiterFullTakesNoNewSession(t *testing.T) {
	l := &FileLimiter{}
	now := time.Now()
	if _, why := l.take("0", SendFileHourMax, 1, now); why != "" {
		t.Fatal(why)
	}
	for i := 1; i < SendFileSessionsMax; i++ {
		if _, why := l.take(fmt.Sprint(i), 1, 1, now.Add(time.Minute)); why != "" {
			t.Fatal(why)
		}
	}
	later := now.Add(2 * time.Minute)
	if why := l.check("yeni", 1, 1, later); !strings.Contains(why, "şu an") {
		t.Fatalf("check of a new session: %q", why)
	}
	if _, why := l.take("yeni", 1, 1, later); !strings.Contains(why, "şu an") {
		t.Fatalf("a new session: %q", why)
	}
	if _, why := l.take("0", 1, 1, later); !strings.Contains(why, "son bir saatte") {
		t.Fatalf("the oldest session's hour started over: %q", why)
	}
	if _, why := l.take("1", 1, 1, later); why != "" {
		t.Fatalf("a session already kept: %q", why)
	}
	if l.size() != SendFileSessionsMax {
		t.Fatalf("kept %d", l.size())
	}
	// The hour of session 0 is over: one new session fits, not two.
	over := now.Add(time.Hour)
	if _, why := l.take("yeni", 1, 1, over); why != "" {
		t.Fatalf("after an hour was over: %q", why)
	}
	if _, why := l.take("yeni2", 1, 1, over); why == "" {
		t.Fatal("a second new session was let in")
	}

	// The tool says so, and opens no card for it.
	f := newSendFixture(t)
	f.host.Limiter = &FileLimiter{}
	for i := 0; i < SendFileSessionsMax; i++ {
		f.host.Limiter.take(fmt.Sprint("dolu", i), 1, 1, f.now)
	}
	res := f.send(f.write(t, filepath.Join(f.outside, "a.txt"), "a"))
	f.nothing(t, res)
	if !strings.Contains(res.Output, "şu an") || len(f.cards) != 0 {
		t.Fatalf("%s, cards %v", res.Output, f.cards)
	}
}

// Fix round 2, finding 1: a path whose last part is a symbolic link is never
// sent. It is not followed: the answer is the same for a target that is there,
// one that is not, and one the tool would refuse or ask about, and no card is
// opened for it.
func TestSendFileSendsNoLink(t *testing.T) {
	first := ""
	for _, target := range []string{"credentials.json", "yok.json", "duz.txt", ".env", ".ssh/config", "klasor", "../other/a.txt", "../other/yok.txt", "link.txt"} {
		for _, person := range []bool{true, false} {
			f := newSendFixture(t)
			for _, path := range []string{"credentials.json", "duz.txt", ".env", ".ssh/config", "klasor/a.txt", filepath.Join(f.outside, "a.txt")} {
				f.write(t, path, "x")
			}
			must(t, os.Symlink("duz.txt", filepath.Join(f.root, "link.txt")))
			must(t, os.Symlink(target, filepath.Join(f.root, "report.txt")))
			if !person {
				f.host.Confirm = nil
			}
			res := f.send("report.txt")
			f.nothing(t, res)
			if first == "" {
				first = res.Output
			}
			if res.Output != first || !strings.Contains(res.Output, "sembolik bağlantı gönderilemez, gerçek yolu ver") || len(f.cards) != 0 || f.snapshots != 0 {
				t.Errorf("-> %s (person %v): %q, want %q; cards %v, snapshots %d", target, person, res.Output, first, f.cards, f.snapshots)
			}
		}
	}
}

// The path the card named becomes a link while the card is open, or a
// directory on it does: what was approved is not what is there, so nothing
// goes - also when the file now behind it is the approved one, moved.
func TestSendFileApprovalIsOfTheRealPath(t *testing.T) {
	for _, what := range []string{"file", "same file moved", "directory", "link turned"} {
		t.Run(what, func(t *testing.T) {
			f := newSendFixture(t)
			dir := filepath.Join(f.root, "conf")
			a := f.write(t, "conf/credentials.json", "onaylanan")
			f.write(t, "baska/credentials.json", "başka")
			must(t, os.Symlink(dir, filepath.Join(f.root, "bag")))
			path := "conf/credentials.json"
			if what == "link turned" {
				path = "bag/credentials.json"
			}
			f.onCard = func() {
				switch what {
				case "file":
					must(t, os.Remove(a))
					must(t, os.Symlink(filepath.Join(f.root, "baska", "credentials.json"), a))
				case "same file moved":
					must(t, os.Rename(a, filepath.Join(dir, "x.json")))
					must(t, os.Symlink("x.json", a))
				case "directory":
					must(t, os.Rename(dir, dir+"-eski"))
					must(t, os.Symlink(filepath.Join(f.root, "baska"), dir))
				case "link turned":
					must(t, os.Remove(filepath.Join(f.root, "bag")))
					must(t, os.Symlink(filepath.Join(f.root, "baska"), filepath.Join(f.root, "bag")))
				}
			}
			f.nothing(t, f.send(path))
			if len(f.cards) != 1 || !strings.Contains(f.cards[0], a+" (boyut bilinmiyor)") {
				t.Fatalf("cards %v", f.cards)
			}
		})
	}
}

// A link among the directories of a path is followed, and every check is of
// the real path: the card names it, the folder it is in decides whether it is
// outside, and what Read never gives stays refused.
func TestSendFileThroughALinkedDirectory(t *testing.T) {
	f := newSendFixture(t)
	out := f.write(t, filepath.Join(f.outside, "d", "a.txt"), "dışarıda")
	secret := f.write(t, "secrets/a.txt", "gizli")
	f.write(t, "ic/a.txt", "içeride")
	f.write(t, ".ssh/config", "x")
	for link, target := range map[string]string{"disari": filepath.Dir(out), "gizli": filepath.Dir(secret), "ic2": filepath.Join(f.root, "ic"), "ev": filepath.Join(f.root, ".ssh")} {
		must(t, os.Symlink(target, filepath.Join(f.root, link)))
	}
	if res := f.send("disari/a.txt"); res.IsError || len(f.cards) != 1 || !strings.Contains(f.cards[0], "Çalışma dizini dışından") || !strings.Contains(f.cards[0], out) {
		t.Fatalf("out of the root: %+v, cards %v", res, f.cards)
	}
	f.cards = nil
	if res := f.send("gizli/a.txt"); res.IsError || len(f.cards) != 1 || !strings.Contains(f.cards[0], secret) || !strings.Contains(f.cards[0], "gizli bilgi içerebilecek dosya") {
		t.Fatalf("into a secrets directory: %+v, cards %v", res, f.cards)
	}
	f.cards = nil
	if res := f.send("ic2/a.txt"); res.IsError || len(f.cards) != 0 {
		t.Fatalf("inside the root: %+v, cards %v", res, f.cards)
	}
	if res := f.send("ev/config"); !res.IsError || !strings.Contains(res.Output, "gizli dosya") || len(f.cards) != 0 {
		t.Fatalf("into .ssh: %+v, cards %v", res, f.cards)
	}
	// Nobody to ask: the same answer whether the file is there or not.
	f.host.Confirm = nil
	there, missing := f.send("disari/a.txt"), f.send("disari/yok.txt")
	if !there.IsError || !strings.Contains(there.Output, "soracak kimse yok") || strings.ReplaceAll(there.Output, "a.txt", "yok.txt") != missing.Output {
		t.Fatalf("%q / %q", there.Output, missing.Output)
	}
}

// Fix round 2, finding 2: a private key under a name that says nothing of it
// asks by its content: its header in the first 4 KiB.
func TestSendFilePrivateKeyContentAsks(t *testing.T) {
	key := func(kind string) string {
		return "-----BEGIN " + kind + "PRIVATE " + "KEY-----\nuydurma\n"
	}
	for name, tc := range map[string]struct {
		content string
		card    bool
	}{
		"pkcs8":         {key(""), true},
		"rsa":           {key("RSA "), true},
		"openssh":       {key("OPENSSH "), true},
		"after a note":  {strings.Repeat("a", 4000) + "\n" + key("EC "), true},
		"past 4 KiB":    {strings.Repeat("a", 4096) + "\n" + key(""), false},
		"public key":    {"-----BEGIN PUBLIC " + "KEY-----\nuydurma\n", false},
		"two lines":     {"-----BEGIN \nPRIVATE " + "KEY-----\n", false},
		"only the word": {"PRIVATE " + "KEY-----", false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSendFixture(t)
			path := f.write(t, "notlar.txt", tc.content)
			res := f.send("notlar.txt")
			if res.IsError || (len(f.cards) == 1) != tc.card || len(f.cards) > 1 {
				t.Fatalf("%+v, cards %v", res, f.cards)
			}
			if !tc.card {
				return
			}
			if !strings.Contains(f.cards[0], path+" (") || !strings.Contains(f.cards[0], "özel anahtar") {
				t.Fatalf("card %q", f.cards[0])
			}
			f.published, f.stored = nil, map[string]string{}
			f.answer = false
			f.nothing(t, f.send("notlar.txt"))
			f.host.Confirm = nil
			res = f.send("notlar.txt")
			f.nothing(t, res)
			if !strings.Contains(res.Output, "soracak kimse yok") {
				t.Fatal(res.Output)
			}
		})
	}
}

// Fix round 3: a key found after a card that did not say the file may hold a
// secret asks once more; refused, nothing of the call goes.
func TestSendFilePrivateKeyAsksAgainAfterAnotherCard(t *testing.T) {
	const reason = "dosya özel anahtar içeriyor"
	content := "-----BEGIN PRIVATE " + "KEY-----\nuydurma\n"
	for name, tc := range map[string]struct {
		path   func(t *testing.T, f *sendFixture) string
		second bool
	}{
		"outside the root": {func(t *testing.T, f *sendFixture) string {
			return f.write(t, filepath.Join(f.outside, "notlar.txt"), content)
		}, true},
		"an ask rule": {func(t *testing.T, f *sendFixture) string {
			f.host.CheckRead = func(Call, string, bool) ReadVerdict { return ReadVerdict{Ask: "kural sorar"} }
			return f.write(t, "notlar.txt", content)
		}, true},
		"the card said secret": {func(t *testing.T, f *sendFixture) string {
			return f.write(t, "sertifika.pem.txt", content)
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSendFixture(t)
			path := tc.path(t, f)
			cards := 1
			if tc.second {
				cards = 2
			}
			if res := f.send(path); res.IsError || len(f.cards) != cards || len(f.published) != 1 {
				t.Fatalf("%+v, cards %v", res, f.cards)
			}
			if !tc.second {
				return
			}
			if strings.Contains(f.cards[0], reason) || !strings.Contains(f.cards[1], reason) || !strings.Contains(f.cards[1], "notlar.txt (") {
				t.Fatalf("cards %q", f.cards)
			}

			f.cards, f.published, f.stored = nil, nil, map[string]string{}
			f.onCard = func() { f.answer = len(f.cards) == 1 }
			other := f.write(t, "b.txt", "b")
			tool := f.tool()
			res := tool.Execute(context.Background(), sendInput("", other, path))
			f.nothing(t, res)
			if len(f.cards) != 2 || res.Code != CodeApprovalDenied || tool.sent != 0 || f.snapshots != f.closed() {
				t.Fatalf("%+v, cards %v, counted %d", res, f.cards, tool.sent)
			}
		})
	}
}

// Fix round 2, finding 3: a file anywhere under a directory whose name looks
// like a secret's asks; what the working directory itself is called, or lies
// in, does not count.
func TestSendFileUnderASecretDirectoryAsks(t *testing.T) {
	for _, path := range []string{"credentials/private.txt", "secrets/config.json", "a/Secrets/b/c.txt", ".kube/config", "x/credentials-eski/a.txt", "sertifika.pem/a.txt"} {
		f := newSendFixture(t)
		f.write(t, path, "x")
		if res := f.send(path); res.IsError || len(f.cards) != 1 || !strings.Contains(f.cards[0], "gizli bilgi içerebilecek dosya") {
			t.Errorf("%s: %+v, cards %v", path, res, f.cards)
		}
		f.host.Confirm = nil
		if res := f.send(path); !res.IsError || !strings.Contains(res.Output, "soracak kimse yok") {
			t.Errorf("%s with nobody to ask: %+v", path, res)
		}
	}
	// Read gives nothing of these at all: refused, no card.
	for _, path := range []string{".ssh/a.txt", "x/.aws/a.txt", ".gnupg/a.txt"} {
		f := newSendFixture(t)
		f.write(t, path, "x")
		res := f.send(path)
		f.nothing(t, res)
		if len(f.cards) != 0 {
			t.Errorf("%s: cards %v", path, f.cards)
		}
	}

	f := newSendFixture(t)
	root := filepath.Join(filepath.Dir(f.root), "secrets", "proje")
	f.write(t, filepath.Join(root, "a.txt"), "a")
	var err error
	if f.wd, err = NewWorkdir(root); err != nil {
		t.Fatal(err)
	}
	if res := f.send("a.txt"); res.IsError || len(f.cards) != 0 {
		t.Fatalf("a working directory under secrets: %+v, cards %v", res, f.cards)
	}
}

// Fix round 2, finding 4: a turn cancelled at any point before the delivery is
// published sends nothing, and a panic is no different: the copies made so far
// are released and the bounds are as they were.
func TestSendFileStopsWhenTheTurnIsCancelled(t *testing.T) {
	for _, when := range []string{"read after the card", "first copy", "during a copy", "last copy", "panic in a copy", "panic in publish"} {
		t.Run(when, func(t *testing.T) {
			f := newSendFixture(t)
			a := f.write(t, filepath.Join(f.outside, "a.txt"), "a")
			b := f.write(t, filepath.Join(f.outside, "b.txt"), "b")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			snapshot, store, publish := f.host.Snapshot, f.host.Store, f.host.Publish
			copies, snapshots := 0, 0
			f.host.Snapshot = func() (*os.File, error) {
				if snapshots++; when == "read after the card" && snapshots == 1 {
					cancel()
				}
				return snapshot()
			}
			f.host.Store = func(name string, body io.Reader) (SentFile, error) {
				copies++
				if when == "during a copy" && copies == 2 {
					cancel()
				}
				if when == "panic in a copy" && copies == 2 {
					panic("uydurma")
				}
				sent, err := store(name, body)
				if when == "first copy" && copies == 1 || when == "last copy" && copies == 2 {
					cancel()
				}
				return sent, err
			}
			f.host.Publish = func(ctx context.Context, d FileDelivery) error {
				if when == "panic in publish" {
					panic("uydurma")
				}
				return publish(ctx, d)
			}
			tool := f.tool()
			registry := NewRegistry()
			registry.Register(tool)
			res := registry.Dispatch(ctx, Call{ID: "c", Name: ToolSendFileToUser, Input: sendInput("", a, b)})
			f.nothing(t, res)
			want := map[string][2]int{"read after the card": {1, 0}, "first copy": {2, 1}, "during a copy": {2, 2}, "last copy": {2, 2}, "panic in a copy": {2, 2}, "panic in publish": {2, 2}}[when]
			if snapshots != want[0] || copies != want[1] {
				t.Errorf("snapshots %d, copies %d, want %v", snapshots, copies, want)
			}
			if f.snapshots != f.closed() {
				t.Errorf("snapshots left open: %d of %d", f.snapshots-f.closed(), f.snapshots)
			}
			if tool.sent != 0 {
				t.Errorf("the turn counts %d", tool.sent)
			}
			if why := f.host.Limiter.check("s1", SendFileHourMax, SendFileHourBytes, f.now); why != "" {
				t.Errorf("the hour still counts them: %s", why)
			}
		})
	}
}

func TestSentFileName(t *testing.T) {
	// A right-to-left override and a zero width space.
	rtl, zero := string(rune(0x202e)), string(rune(0x200b))
	for in, want := range map[string]string{
		"rapor.pdf":                "rapor.pdf",
		"a" + rtl + "fdp.exe":      "afdp.exe",
		"sat\nır" + zero + ".txt":  "sat ır.txt",
		`a\b/c.txt`:                "a_b_c.txt",
		"\x1b[31mx.txt":            "[31mx.txt",
		zero:                       "dosya",
		"bozuk" + "\xff" + "a.txt": "bozuk_a.txt",
		"  boşluk   çok .md ":      "boşluk çok .md",
	} {
		if got := SentFileName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	long := SentFileName(strings.Repeat("ş", 300) + ".txt")
	if utf8.RuneCountInString(long) != SendFileNameMaxChars || !strings.HasSuffix(long, "ş.txt") {
		t.Fatalf("long name %q", long)
	}
}

// The call as it is shown: the caption masked and cleaned, the paths as they
// are, nothing else.
func TestSendFileShownInput(t *testing.T) {
	tool := NewSendFileToUser(nil, nil)
	key := "sk-" + "ant-api03-" + strings.Repeat("A1b2", 12)
	in, _ := json.Marshal(map[string]any{"paths": []string{"a b.txt", "/x/y.md"}, "caption": "anahtar " + key, "extra": key})
	got := ShownInput(tool, in)
	if bytes.Contains(got, []byte(key)) || !bytes.Contains(got, []byte(`"paths":["a b.txt","/x/y.md"]`)) || bytes.Contains(got, []byte("extra")) {
		t.Fatalf("shown %s", got)
	}
	for _, bad := range []string{`[]`, `nope`, `{"paths":"` + strings.Repeat("x", SendFileInputMaxBytes) + `"}`} {
		if got := string(ShownInput(tool, json.RawMessage(bad))); got != `{}` {
			t.Fatalf("shown of %.20s: %s", bad, got)
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
