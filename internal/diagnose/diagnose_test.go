package diagnose

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestMaskKeepsTheProgramsWordsOnly(t *testing.T) {
	m := newMasker([]string{"ayseyilmaz", "Ayşe Can Yılmaz", "Şen", "Ayses-MacBook-Pro.local"})
	for in, want := range map[string]string{
		`open /Users/ayseyilmaz/Documents/Acme Teklifi.pdf: permission denied`: `open [yol]: permission denied`,
		`open "/Users/x/Gizli Dosya.txt": yok`:                                 `open [metin]: yok`,
		`at run (/Users/x/amadeus/apps/dashboard/backend/dist/main.js:12:3)`:   `at run (apps/dashboard/backend/dist/main.js:12:3)`,
		`read ~/Notlar/a.md: EOF`:                                              `read [yol]: EOF`,
		`GET https://user:pw@evim.example.com/a?b=c failed`:                    `GET [adres] failed`,
		`POST https://api.anthropic.com/v1/messages?x=1: 500`:                  `POST https api.anthropic.com 500`,
		`dial tcp 192.168.1.20:443 and 127.0.0.1:3100`:                         `dial tcp [adres]:443 and 127.0.0.1:3100`,
		`account ayse.y@example.com cooling`:                                   `account [e-posta] cooling`,
		`session 0b9f4f3e-1111-4222-8333-444455556666 closed`:                  `session [kimlik] closed`,
		`body {"title":"Annemin doğum günü"}`:                                  `body [veri]`,
		`title “Annemin doğum günü” kaydedilemedi`:                             `title [metin] kaydedilemedi`,
		`unterminated "Annemin doğum günü`:                                     `unterminated [metin]`,
		`AYŞE ile ayseyilmaz-mac, provider can`:                                `[ad] ile [ad]-mac, provider [ad]`,
		`open /Users/o/docs/[tıbbi]/Teklif (Ayla Hanım).pdf: denied`:           `open [yol]: denied`,
		`open C:\Users\musteri\notlar.txt: denied`:                             `open [yol]: denied`,
		`connect [fe80::1]:443 and fe80::2: refused, 10:00:00, ::1`:            `connect [[adres]]:443 and [adres]: refused, 10:00:00, ::1`,
		`dial relay.office.internal failed`:                                    `dial [adres] failed`,
		`user Şen connected, Şen, şenlik`:                                      `user [ad] connected, [ad], şenlik`,
		`token=abcd1234 rejected`:                                              `token=[gizlendi] rejected`,
		`the bot's reply isn't ready`:                                          `the bot's reply isn't ready`,
		`taskrunner: 3/4 tasks, HTTP/1.1 200`:                                  `taskrunner: 3/4 tasks, HTTP/1.1 200`,
	} {
		if got := m.line(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}

func fixture(t *testing.T) (Config, func(name, body string)) {
	t.Helper()
	home := t.TempDir()
	return Config{Now: time.Date(2026, 12, 25, 20, 0, 0, 0, time.UTC), Home: home, AppVersion: "0.1.0", Version: "dev",
			GatewayURL: "http://127.0.0.1:1", BackendURL: "http://127.0.0.1:1", Names: []string{"ayseyilmaz"},
			Run: func(_ context.Context, name string, _ ...string) (string, error) {
				switch filepath.Base(name) {
				case "claude":
					return "2.1.358 (Claude Code) ayseyilmaz\n", nil
				case "df":
					return "Filesystem 1024-blocks Used Available Capacity\n/dev/disk1 100 50 52428800 50% /\n", nil
				}
				return "", fs.ErrNotExist
			}}, func(name, body string) {
			p := filepath.Join(home, "Library", "Application Support", "@amadeus", name)
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
}

func text(t *testing.T, c Config) string {
	t.Helper()
	var b strings.Builder
	if err := Write(context.Background(), &b, c); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestTheFileIsWrittenWithEverythingDown(t *testing.T) {
	c, _ := fixture(t)
	out := text(t, c)
	wants := []string{"uygulama: 0.1.0", "claude: 2.1.358\n", "codex: yok", "gateway: cevap vermiyor", "backend: cevap vermiyor",
		"boş alan: 50.0 GB", "veritabanı: dosya yok", "okunamadı (dosya yok)"}
	// Only macOS keeps the app's crash reports where they can be counted.
	if runtime.GOOS == "darwin" {
		wants = append(wants, "çökme raporu: yok")
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "ayseyilmaz") || strings.Contains(out, c.Home) {
		t.Fatal("the name or the home directory is in the file")
	}
}

func TestLogsAreGroupedMaskedAndBounded(t *testing.T) {
	c, write := fixture(t)
	var b strings.Builder
	b.WriteString("2026/11/01 10:00:00 gateway: too old\n")
	for i := range 250 {
		b.WriteString("2026/12/24 10:00:0" + string(rune('0'+i%10)) + " taskrunner: görev " + string(rune('1'+i%9)) + " düştü\n")
	}
	b.WriteString("2026/12/25 10:00:00 vault search: annemin hastalığı 3 sonuç\n")
	b.WriteString("2026/12/25 11:00:00 rooms: /Users/ayseyilmaz/x: busy\n")
	write("gateway/stderr.log", b.String())
	write("backend/stderr.log", "\x1b[31m[Nest] 12  - \x1b[39m11/01/2026, 1:00:00 PM   ERROR [X] eski\n    at f (/x/node_modules/y.js:1:2)\nError: listen EADDRINUSE: address already in use\n}\n")
	out := text(t, c)
	for _, want := range []string{"x250   taskrunner: görev", "rooms: [yol]: busy", "(1 satır kişisel", "2026-11-01 13:00  x1     ERROR [X] eski", "tarih yok         x1     Error: listen EADDRINUSE"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	for _, bad := range []string{"too old", "annemin", "node_modules", "ayseyilmaz"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q is in the file", bad)
		}
	}
	// The tail of a big file: a line cut in half is not taken.
	write("gateway/stderr.log", "2026/12/25 10:00:00 password=\""+strings.Repeat("s", logTail)+"\"\n2026/12/25 10:00:01 gateway: son satır\n")
	if out := text(t, c); strings.Contains(out, "sssss") || !strings.Contains(out, "gateway: son satır") {
		t.Fatal("a cut line was taken, or the last one was not")
	}
}

func TestTheRestOfAPrivateMessageIsNotTaken(t *testing.T) {
	c, write := fixture(t)
	write("gateway/stderr.log", "2026/12/25 10:00:00 prompt:\nannemin hastalığı\nError: annemin ilacı\n"+
		"2026/12/25 10:00:01 title \"iki\nError: satırlık başlık\"\n"+
		"2026/12/25 10:00:02 key:\n-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANsentetik\n-----END PRIVATE KEY-----\n"+
		"2026/12/25 10:00:02 router: account a: exit code 1: Error: annemin sonucu\n"+
		"2026/12/25 10:00:03 gateway: bitti\nfatal: Authentication failed\n")
	out := text(t, c)
	for _, bad := range []string{"annemin", "satırlık", "PRIVATE KEY", "MIIE"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q is in the file:\n%s", bad, out)
		}
	}
	for _, want := range []string{"gateway: bitti", "exit code 1 [CLI çıktısı]", "fatal: Authentication failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestTheServicesAnswer(t *testing.T) {
	c, _ := fixture(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/meta" {
			_, _ = w.Write([]byte(`{"gateway_version":"abc1234","storage_blocked":true,"capabilities":["chat.stream","provider.usage"]}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	c.GatewayURL, c.BackendURL = srv.URL, srv.URL
	out := text(t, c)
	for _, want := range []string{"gateway: çalışıyor, sürüm abc1234", "ERİŞİMİ KESİK", "chat.stream provider.usage", "backend: çalışıyor (HTTP 401)"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestThePackagedAppsOwnFolders(t *testing.T) {
	c, _ := fixture(t)
	c.Packaged = true
	logs := filepath.Join(c.Home, ".amadeus", "app", "logs")
	if err := os.MkdirAll(logs, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logs, "gateway.log"), []byte("2026/12/25 10:00:00 gateway: listen failed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := Write(context.Background(), &b, c); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "listen failed") || strings.Contains(b.String(), "açılış günlüğü") {
		t.Fatal(b.String())
	}
}
