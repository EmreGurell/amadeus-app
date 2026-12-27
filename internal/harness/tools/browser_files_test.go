package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/browser"
)

type filesRig struct {
	t     *testing.T
	dir   string // the working directory
	out   string // beside it
	f     *fakeAct
	host  BrowserActHost
	cards []string
	say   bool
}

func newFilesRig(t *testing.T) *filesRig {
	real, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &filesRig{t: t, dir: filepath.Join(real, "is"), out: filepath.Join(real, "baska"), say: true,
		f: &fakeAct{steps: []browser.Step{{Host: "a.com", Name: "Belge", Ask: true, Why: "x"}}}}
	for _, d := range []string{r.dir, r.out} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	wd, err := NewWorkdir(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigurePathAccess([]string{real})
	r.host = BrowserActHost{Backend: r.f, Chat: "s", Workdir: wd, Save: true,
		Files: &FileHost{Snapshot: func() (*os.File, error) {
			f, err := os.CreateTemp(t.TempDir(), "kopya")
			return f, err
		}},
		Confirm: func(_ context.Context, _ Call, card string) (bool, string) {
			if r.f.held != 1 {
				t.Error("the page is not held")
			}
			r.cards = append(r.cards, card)
			return r.say, "ret"
		}}
	return r
}

func (r *filesRig) put(path, text string) string {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		r.t.Fatal(err)
	}
	return path
}

func (r *filesRig) do(in map[string]any) Result {
	r.t.Helper()
	r.cards, r.f.calls, r.f.given = nil, nil, nil
	raw, _ := json.Marshal(in)
	return NewBrowserAct(r.host).Execute(context.Background(), raw)
}

func TestBrowserUploadAsksOnceForEveryFile(t *testing.T) {
	r := newFilesRig(t)
	r.put(filepath.Join(r.dir, "a.txt"), "bir")
	far := r.put(filepath.Join(r.out, "b.txt"), "iki")
	up := func(paths ...string) Result {
		return r.do(map[string]any{"action": "upload", "element": 1, "paths": paths})
	}
	wantText(t, up("a.txt", far), "Dosya alana verildi")
	if len(r.cards) != 1 || !strings.Contains(r.cards[0], "Site: a.com\n“Belge” alanına şu dosyalar verilecek:\n• "+filepath.Join(r.dir, "a.txt")+" (3 bayt)\n• "+far+" (boyut bilinmiyor) [çalışma dizini dışından]") {
		t.Fatalf("%q", r.cards)
	}
	if got := strings.Join(r.f.given, " "); got != "a.txt=bir b.txt=iki" {
		t.Fatal(got)
	}
	// Refused by the person: the site gets nothing.
	r.say = false
	wantFail(t, up("a.txt"), ClassDenied, "onaylamadı")
	if len(r.f.given) != 0 {
		t.Fatal(r.f.given)
	}
	r.say = true
	// Never, and without a card.
	r.put(filepath.Join(r.dir, ".env"), "A=1")
	r.put(filepath.Join(r.dir, "server.key"), "x")
	r.put(filepath.Join(r.dir, "secrets", "a.txt"), "x")
	r.put(filepath.Join(r.dir, "not.txt"), strings.Repeat("a", 9000)+"\n-----BEGIN PRIVATE KEY-----\n")
	for _, c := range []struct{ path, text string }{{".env", ""}, {"server.key", ""}, {"secrets/a.txt", "gizli"}, {"not.txt", "özel anahtar"}, {"yok.txt", ""}, {".", ""}} {
		if res := up("a.txt", c.path); !res.IsError || !strings.Contains(res.Output, c.text) || len(r.cards) != 0 || len(r.f.given) != 0 {
			t.Errorf("%s: %+v %q", c.path, res, r.cards)
		}
	}
	// A key found only after the card.
	key := r.put(filepath.Join(r.out, "not.txt"), "-----BEGIN RSA PRIVATE KEY-----\n")
	wantFail(t, up(key), ClassDenied, "özel anahtar")
	if len(r.f.given) != 0 {
		t.Fatal(r.f.given)
	}
	wantFail(t, up("a.txt", "./a.txt"), ClassInvalidInput, "birden çok")
	r.host.Confirm = nil
	wantFail(t, up("a.txt"), ClassDenied, "kimse yok")
	r.host.Files = nil
	wantFail(t, up("a.txt"), ClassDenied, "bu oturumda")
}

func TestBrowserDownloadKeepsWhatIsThere(t *testing.T) {
	r := newFilesRig(t)
	r.f.steps[0].URL, r.f.steps[0].To = "https://b.com/a.pdf", "b.com"
	get := func(name, body string) Result {
		r.f.file, r.f.body = browser.Downloaded{Name: name, URL: "https://b.com/a.pdf", Size: int64(len(body))}, body
		return r.do(map[string]any{"action": "download", "element": 1})
	}
	has := func(name, want string) {
		t.Helper()
		if b, err := os.ReadFile(filepath.Join(r.dir, browserDownloadDir, name)); err != nil || string(b) != want {
			t.Fatalf("%s: %q %v", name, b, err)
		}
	}
	wantText(t, get("a.pdf", "bir"), "indirilenler/a.pdf (3 bayt)", "b.com")
	if len(r.cards) != 1 || r.cards[0] != "Site: a.com\n“Belge” bağlantısındaki dosya indirilip indirilenler klasörüne kaydedilecek\nAdres: “https://b.com/a.pdf”\nGideceği site: b.com" {
		t.Fatalf("%q", r.cards)
	}
	wantText(t, get("a.pdf", "iki"), "indirilenler/a (2).pdf")
	has("a.pdf", "bir")
	has("a (2).pdf", "iki")
	wantText(t, get("../../.zshrc", "x"), "indirilenler/_.._.zshrc")
	wantText(t, get("CLAUDE.md", "x"), "indirilenler/indirilen-CLAUDE.md")
	// Less than was told: nothing is left.
	r.f.file, r.f.body = browser.Downloaded{Name: "yarim.pdf", Size: 9}, "x"
	if res := r.do(map[string]any{"action": "download", "element": 1}); !res.IsError {
		t.Fatal(res)
	}
	if _, err := os.Stat(filepath.Join(r.dir, browserDownloadDir, "yarim.pdf")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	r.say = false
	wantFail(t, get("b.pdf", "x"), ClassDenied, "onaylamadı")
	r.say = true
	r.host.CheckWrite = func(_ Call, path string) *Result {
		res := Fail(ClassDenied, "%s olmaz", path)
		return &res
	}
	wantFail(t, get("b.pdf", "x"), ClassDenied, "indirilenler/b.pdf olmaz")
	r.host.CheckWrite = nil
	r.host.Save = false
	wantFail(t, get("b.pdf", "x"), ClassDenied, "dosya yazılamıyor")
	r.host.Save = true
	// The folder is a link out of the working directory.
	if err := os.RemoveAll(filepath.Join(r.dir, browserDownloadDir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(r.out, filepath.Join(r.dir, browserDownloadDir)); err != nil {
		t.Fatal(err)
	}
	if res := get("b.pdf", "x"); !res.IsError {
		t.Fatal(res)
	}
	if left, _ := os.ReadDir(r.out); len(left) != 0 {
		t.Fatal(left)
	}
	// Or to another folder of it.
	if err := os.Remove(filepath.Join(r.dir, browserDownloadDir)); err != nil {
		t.Fatal(err)
	}
	r.put(filepath.Join(r.dir, "src", "a.txt"), "x")
	if err := os.Symlink("src", filepath.Join(r.dir, browserDownloadDir)); err != nil {
		t.Fatal(err)
	}
	if res := get("b.pdf", "x"); !res.IsError {
		t.Fatal(res)
	}
	if left, _ := os.ReadDir(filepath.Join(r.dir, "src")); len(left) != 1 {
		t.Fatal(left)
	}
}

func TestDownloadName(t *testing.T) {
	for in, want := range map[string]string{"": "dosya", " .. ": "dosya", ".env": "env", "a/b\\c.txt": "a_b_c.txt", "fatura\u202efdp.exe": "faturafdp.exe",
		"claude.MD": "indirilen-claude.MD", ".AGENTS.md": "indirilen-AGENTS.md", "a:b?.pdf": "a_b_.pdf", "not.md.txt": "not.md.txt"} {
		if got := downloadName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
