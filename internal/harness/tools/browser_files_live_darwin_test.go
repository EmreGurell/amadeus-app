package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"amadeus/internal/browser"
)

// Live (see liveBrowser): files to and from a site, through the real cage.
func TestBrowserLiveFiles(t *testing.T) {
	s, _ := liveBrowser(t, none, 0)
	var mu sync.Mutex
	var log []string
	did := func() string {
		mu.Lock()
		defer mu.Unlock()
		out := strings.Join(log, "\n")
		log = nil
		return out
	}
	frame := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><body><input type="file" id="i" style="display:none" onchange="this.after('çerçeve aldı '+this.files[0].name)"><button onclick="i.click()">Çerçeveden seç</button>`)
	}))
	t.Cleanup(frame.Close)
	big := strings.Repeat("0123456789abcdef", 1<<16) // 1 MB
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/giris" {
			fmt.Fprint(w, "<!doctype html><h1>Giriş yap</h1>")
			return
		}
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "oturum", Value: "var"})
		fmt.Fprint(w, `<!doctype html><title>Dosyalar</title><body><h1>Dosyalar</h1>
<form action="/yukle" method="post" enctype="multipart/form-data"><label>Belge <input type="file" name="d" multiple></label> <button>Yükle</button></form>
<input type="file" id="gizli" style="display:none" onchange="fetch('/hemen?'+this.files[0].name,{method:'POST',body:this.files[0]}).then(()=>{son.textContent='Kendiliğinden gitti'})"><button onclick="gizli.click()">Resim seç</button><p id="son"></p>
<button onclick="son.textContent='Bir şey açılmadı'">Boş düğme</button>
<a href="/rapor.pdf">Rapor</a> <a href="/ek" download>Ek dosya</a> <a href="/yok.pdf">Olmayan</a> <a href="/giris">Oturum isteyen</a>
<a id="b" download="liste.csv">Liste</a> <button onclick="const a=document.createElement('a');a.href=b.href;a.download='uretilen.csv';a.click()">Dışa aktar</button>
<button onclick="window.open('/ek')">Pencerede indir</button> <button onclick="const f=document.createElement('iframe');f.hidden=true;f.src='/ek';document.body.append(f)">Çerçevede indir</button>
<form action="/uret" method="post"><label>Ay <input name="ay" value="Mart"></label><button>Fatura üret</button></form>
<a href="/buyuk">Çok büyük</a> <a href="/yarim">Yarım kalan</a>
<iframe src="`+strings.Replace(frame.URL, "127.0.0.1", "localhost", 1)+`/"></iframe>
<script>b.href=URL.createObjectURL(new Blob(['a;b\n1;2']))</script>`)
	})
	mux.HandleFunc("/yukle", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(32 << 20)
		var got []string
		for _, h := range r.MultipartForm.File["d"] {
			f, _ := h.Open()
			sum := sha256.New()
			n, _ := io.Copy(sum, f)
			got = append(got, fmt.Sprintf("%s %d %s", h.Filename, n, hex.EncodeToString(sum.Sum(nil))[:12]))
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<!doctype html><h1>Geldi: "+strings.Join(got, ", ")+"</h1>")
	})
	mux.HandleFunc("/hemen", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		log = append(log, r.URL.RawQuery+"="+string(b))
		mu.Unlock()
	})
	mux.HandleFunc("/rapor.pdf", func(w http.ResponseWriter, r *http.Request) { // shown, not a file, to a browser
		c, _ := r.Cookie("oturum")
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "rapor ", c != nil && c.Value == "var")
	})
	mux.HandleFunc("/ek", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="ek dosya.bin"`)
		fmt.Fprint(w, big)
	})
	mux.HandleFunc("/uret", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		w.Header().Set("Content-Disposition", `attachment; filename*=UTF-8''fatura-`+r.PostFormValue("ay")+`.txt`)
		fmt.Fprint(w, "fatura")
	})
	mux.HandleFunc("/buyuk", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(browser.MaxDownload+1))
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = io.CopyN(w, zeros{}, 1<<20)
		<-r.Context().Done()
	})
	mux.HandleFunc("/yarim", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100000")
		w.Header().Set("Content-Type", "application/octet-stream")
		fmt.Fprint(w, "x")
	})
	site := httptest.NewServer(mux)
	t.Cleanup(site.Close)

	files := newFilesRig(t)
	r := newActRig(t, s)
	r.act.host.Workdir, r.act.host.Save, r.act.host.Files = files.host.Workdir, true, files.host.Files
	files.put(filepath.Join(files.dir, "a.txt"), "ilk dosya")
	files.put(filepath.Join(files.dir, "büyük.bin"), big)
	up := func(text string, paths ...string) Result {
		t.Helper()
		return r.do(`{"action":"upload","element":` + r.n(text) + `,"paths":["` + strings.Join(paths, `","`) + `"]}`)
	}
	down := func(text string) Result {
		t.Helper()
		return r.do(`{"action":"download","element":` + r.n(text) + `}`)
	}
	asked := func(wants ...string) {
		t.Helper()
		if len(r.cards) != 1 {
			t.Fatalf("cards: %q", r.cards)
		}
		for _, w := range wants {
			if !strings.Contains(r.cards[0], w) {
				t.Fatalf("card misses %q:\n%s", w, r.cards[0])
			}
		}
	}
	has := func(name, want string) {
		t.Helper()
		path := filepath.Join(files.dir, browserDownloadDir, name)
		b, err := os.ReadFile(path)
		if err != nil || string(b) != want {
			t.Fatalf("%s: %d bytes %v", name, len(b), err)
		}
		if n, err := unix.Getxattr(path, "com.apple.quarantine", nil); err != nil || n == 0 {
			t.Fatalf("%s is not marked: %v", name, err)
		}
	}
	t.Log(r.open(site.URL))

	// To a field, then sent by a step of its own.
	r.say = func(string) bool { return false }
	wantFail(t, up("Belge", "a.txt"), ClassDenied, "onaylamadı")
	r.say = func(string) bool { return true }
	wantText(t, up("Belge", "a.txt", "büyük.bin"), "alana verildi")
	asked("Site: "+strings.TrimPrefix(site.URL, "http://"), "alanına", "a.txt (9 bayt)", "büyük.bin (1 MB)")
	sum := sha256.Sum256([]byte(big))
	wantText(t, r.click("düğme: Yükle"), "a.txt 9 ", fmt.Sprintf("büyük.bin %d %s", len(big), hex.EncodeToString(sum[:])[:12]))
	asked("form gönderilecek", "a.txt, büyük.bin")

	// Through a button that opens a chooser; the page sends it on by itself.
	r.open(site.URL)
	wantText(t, up("düğme: Resim seç", "a.txt"), "Kendiliğinden gitti")
	asked("öğesine basılacak ve açılan dosya seçicisine")
	if got := did(); got != "a.txt=ilk dosya" {
		t.Fatal(got)
	}
	wantFail(t, up("düğme: Resim seç", "a.txt", "büyük.bin"), ClassInvalidInput, "tek dosya")
	if got := did(); got != "" {
		t.Fatal(got)
	}
	wantFail(t, up("düğme: Boş düğme", "a.txt"), ClassInvalidInput, "açılmadı")
	wantFail(t, up("düğme: Yükle", "a.txt"), ClassInvalidInput, "formu gönderiyor")
	r.open(site.URL)
	wantText(t, up("düğme: Çerçeveden seç", "a.txt"), "çerçeve aldı a.txt")
	asked("içindeki çerçeve: localhost")

	// Downloads.
	r.open(site.URL)
	wantText(t, down("Rapor"), "indirilenler/rapor.pdf")
	asked("Adres: “" + site.URL + "/rapor.pdf”")
	has("rapor.pdf", "rapor true")
	wantText(t, down("Ek dosya"), "indirilenler/ek dosya.bin (1 MB)")
	has("ek dosya.bin", big)
	wantFail(t, down("Olmayan"), ClassInvalidInput, "HTTP 404")
	wantText(t, down("Oturum isteyen"), "web sayfası olarak")
	wantText(t, down("Liste"), "indirilenler/liste.csv")
	has("liste.csv", "a;b\n1;2")
	wantText(t, down("düğme: Dışa aktar"), "indirilenler/uretilen.csv")
	asked("öğesine basılacak, başlattığı indirme")
	wantText(t, down("düğme: Pencerede indir"), "indirilenler/ek dosya (2).bin")
	wantText(t, down("düğme: Çerçevede indir"), "indirilenler/ek dosya (3).bin")
	wantText(t, down("düğme: Fatura üret"), "indirilenler/fatura-Mart.txt")
	asked("“Ay”: “Mart”")
	has("fatura-Mart.txt", "fatura")
	wantFail(t, down("Çok büyük"), ClassInvalidInput, "sınırını aşıyor")
	wantFail(t, down("Yarım kalan"), ClassTimeout, "yarıda kaldı")
	wantFail(t, down("düğme: Boş düğme"), ClassInvalidInput, "başlamadı")
	// Outside the step a download is refused as before.
	wantFail(t, useBrowser(t, r.look, `{"action":"open","url":"`+site.URL+`/ek"}`), ClassInvalidInput, "action=download")
	r.open(site.URL)
	wantText(t, r.click("düğme: Çerçevede indir"))
	time.Sleep(500 * time.Millisecond)
	left, _ := os.ReadDir(filepath.Join(files.dir, browserDownloadDir))
	if len(left) != 8 {
		t.Fatal(left)
	}
	home := os.Getenv("BROWSER_LIVE_HOME")
	if got, _ := filepath.Glob(filepath.Join(home, ".amadeus", "browser", "cache", "run-*", "downloads", "*")); len(got) != 0 {
		t.Fatalf("left in the run directory: %v", got)
	}
	// What was given to the page goes with it.
	wantText(t, useBrowser(t, r.look, `{"action":"close"}`))
	for try := 0; ; try++ {
		got, _ := filepath.Glob(filepath.Join(home, ".amadeus", "browser", "cache", "run-*", "uploads", "*"))
		if len(got) == 0 {
			break
		}
		if try == 50 {
			t.Fatalf("left in the run directory: %v", got)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }
