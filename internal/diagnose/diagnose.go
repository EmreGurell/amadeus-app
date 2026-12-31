// Package diagnose writes the diagnostics file (H9.4): one plain text file
// the person can read before giving it to anyone. It works with the gateway
// and the backend down, which is when it is needed, so it stands on nothing
// but the files and two requests to this machine. Nothing is sent anywhere.
//
// Left out on purpose: chats, memory, settings, accounts, keys. Of the logs
// only kinds of lines are taken, masked (mask.go), with their counts.
package diagnose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Config is where to look; zero fields are left out of the file.
type Config struct {
	Now        time.Time
	Home       string
	AppVersion string
	Version    string // of this command
	// Packaged: the released app, which keeps its data and logs in a folder of its own.
	Packaged   bool
	GatewayURL string
	BackendURL string
	// Names are the person's and the machine's names, masked everywhere.
	Names []string
	// Run runs a command of this machine and returns its output.
	Run func(ctx context.Context, name string, args ...string) (string, error)
}

// Write writes the file to w.
func Write(ctx context.Context, w io.Writer, c Config) error {
	var b strings.Builder
	fmt.Fprintf(&b, "Amadeus tanı paketi\nOluşturuldu: %s\n\n", c.Now.Format("2006-01-02 15:04 -07:00"))
	b.WriteString(`Bu dosya yalnız bu bilgisayara yazıldı, hiçbir yere gönderilmedi.
İçinde: sürümler, servislerin durumu, dosya boyutları, günlüklerdeki hata türleri.
İçinde yok: sohbetler, bellek, ayarlar, hesaplar, anahtarlar.
Yollar, adresler, tırnak içindeki metinler, senin ve bilgisayarının adı gizlendi. Bot,
bağlayıcı ve başka adlar görünebilir; paylaşmadan önce bir göz at.
`)
	c.versions(ctx, &b)
	c.services(ctx, &b)
	c.files(ctx, &b)
	m := newMasker(c.Names)
	places := c.places()
	writeLog(&b, "gateway", filepath.Join(c.Home, places.gatewayLog), c.Now, m)
	writeLog(&b, "backend", filepath.Join(c.Home, places.backendLog), c.Now, m)
	_, err := io.WriteString(w, b.String())
	return err
}

var versionRe = regexp.MustCompile(`\d+\.\d+[0-9A-Za-z.+-]*`)

// version is the version number in a command's output, nothing else of it.
func (c Config) version(ctx context.Context, name string, args ...string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := c.Run(ctx, name, args...)
	if v := versionRe.FindString(out); err == nil && v != "" {
		return v
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, exec.ErrNotFound) {
		return "yok"
	}
	return "öğrenilemedi"
}

func (c Config) versions(ctx context.Context, b *strings.Builder) {
	b.WriteString("\n== Sürümler ==\n")
	app := versionRe.FindString(c.AppVersion)
	if app == "" {
		app = "bilinmiyor"
	}
	fmt.Fprintf(b, "uygulama: %s\namadeus: %s\n", app, c.Version)
	fmt.Fprintf(b, "sistem: %s %s (%s)\n", runtime.GOOS, c.systemVersion(ctx), runtime.GOARCH)
	for _, tool := range []string{"claude", "codex", "agy", "node"} {
		fmt.Fprintf(b, "%s: %s\n", tool, c.version(ctx, c.find(tool), "--version"))
	}
}

func (c Config) systemVersion(ctx context.Context) string {
	if runtime.GOOS == "windows" {
		return c.version(ctx, "cmd", "/c", "ver")
	}
	return c.version(ctx, "/usr/bin/sw_vers", "-productVersion")
}

// places are the files looked at, under the home folder.
type places struct{ database, gatewayLog, backendLog, backendStart string }

func (c Config) places() places {
	if c.Packaged { // apps/dashboard-v2/src-tauri/src/bundled.rs
		app := filepath.Join(".amadeus", "app")
		return places{filepath.Join(app, "dashboard.db"), filepath.Join(app, "logs", "gateway.log"), filepath.Join(app, "logs", "backend.log"), ""}
	}
	logs := filepath.Join("Library", "Application Support", "@amadeus")
	return places{filepath.Join(".amadeus", "dashboard", "dashboard.db"), filepath.Join(logs, "gateway", "stderr.log"),
		filepath.Join(logs, "backend", "stderr.log"), filepath.Join(logs, "backend", "stdout.log")}
}

// find is where a tool stands: an app started from the Finder has a bare PATH.
// On Windows clipath has put the installers' folders on it.
func (c Config) find(tool string) string {
	if runtime.GOOS == "windows" {
		return tool
	}
	for _, dir := range []string{filepath.Join(c.Home, ".local", "bin"), "/opt/homebrew/bin", "/usr/local/bin"} {
		p := filepath.Join(dir, tool)
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			return p
		}
	}
	return tool
}

func (c Config) services(ctx context.Context, b *strings.Builder) {
	b.WriteString("\n== Servisler ==\n")
	client := &http.Client{Timeout: 3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(url string) (int, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return 0, nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return resp.StatusCode, body, err
	}
	status, body, err := get(c.GatewayURL + "/v1/meta")
	var meta struct {
		GatewayVersion string   `json:"gateway_version"`
		StorageBlocked bool     `json:"storage_blocked"`
		Capabilities   []string `json:"capabilities"`
	}
	switch {
	case err != nil:
		b.WriteString("gateway: cevap vermiyor\n")
	case status != http.StatusOK || json.Unmarshal(body, &meta) != nil:
		fmt.Fprintf(b, "gateway: beklenmeyen cevap (HTTP %d)\n", status)
	default:
		m := newMasker(c.Names)
		fmt.Fprintf(b, "gateway: çalışıyor, sürüm %s\n", m.line(meta.GatewayVersion))
		if meta.StorageBlocked {
			b.WriteString("gateway: DOSYALARA ERİŞİMİ KESİK\n")
		}
		fmt.Fprintf(b, "yetenekler: %s\n", m.line(strings.Join(meta.Capabilities, " ")))
	}
	if status, _, err = get(c.BackendURL + "/"); err != nil {
		b.WriteString("backend: cevap vermiyor\n")
	} else {
		fmt.Fprintf(b, "backend: çalışıyor (HTTP %d)\n", status)
	}
}

func (c Config) files(ctx context.Context, b *strings.Builder) {
	b.WriteString("\n== Disk ve dosyalar ==\n")
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	free := "öğrenilemedi"
	if n, ok := freeBytes(c.Home); ok {
		free = fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	} else if out, err := c.Run(ctx, "/bin/df", "-k", c.Home); err == nil {
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if f := strings.Fields(lines[len(lines)-1]); len(f) > 3 {
			var kb int64
			if _, err := fmt.Sscan(f[3], &kb); err == nil {
				free = fmt.Sprintf("%.1f GB", float64(kb)/(1<<20))
			}
		}
	}
	fmt.Fprintf(b, "boş alan: %s\n", free)
	places := c.places()
	for _, f := range []struct{ name, path string }{
		{"veritabanı", places.database},
		{"gateway günlüğü", places.gatewayLog},
		{"backend günlüğü", places.backendLog},
		{"backend açılış günlüğü", places.backendStart},
	} {
		if f.path == "" {
			continue
		}
		info, err := os.Stat(filepath.Join(c.Home, f.path))
		if err != nil {
			fmt.Fprintf(b, "%s: %s\n", f.name, errKind(err))
			continue
		}
		fmt.Fprintf(b, "%s: %.1f MB, son yazma %s\n", f.name, float64(info.Size())/(1<<20), info.ModTime().In(c.Now.Location()).Format("2006-01-02 15:04"))
	}
	if runtime.GOOS != "darwin" {
		return
	}
	// The app crashes into the system's own reports: how many and when.
	reports, _ := os.ReadDir(filepath.Join(c.Home, "Library", "Logs", "DiagnosticReports"))
	n, last := 0, time.Time{}
	for _, r := range reports {
		base := strings.ToLower(r.Name())
		if !strings.HasSuffix(base, ".ips") || !strings.HasPrefix(base, "dashboard-v2") && !strings.HasPrefix(base, "amadeus") {
			continue
		}
		if info, err := r.Info(); err == nil {
			n++
			if info.ModTime().After(last) {
				last = info.ModTime()
			}
		}
	}
	if n == 0 {
		b.WriteString("çökme raporu: yok\n")
	} else {
		fmt.Fprintf(b, "çökme raporu: %d, sonuncusu %s\n", n, last.In(c.Now.Location()).Format("2006-01-02 15:04"))
	}
}

// errKind is an error's kind without its path.
func errKind(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "dosya yok"
	case errors.Is(err, fs.ErrPermission):
		return "erişim izni yok"
	default:
		return "okuma hatası"
	}
}
