package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeOllama serves the /api/chat wire format the native engine's adapter
// speaks, replaying one scripted turn per request.
//
// A real HTTP server rather than a stub Provider: runChat assembles its own
// provider from the account table, so faking anything above the wire would
// skip exactly the wiring under test.
type fakeOllama struct {
	turns []string
	// before, when set, runs before request idx is answered (a test changes
	// the disk between two turns there).
	before func(idx int)

	mu    sync.Mutex
	calls int
}

func (f *fakeOllama) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		idx := f.calls
		f.calls++
		f.mu.Unlock()
		if f.before != nil {
			f.before(idx)
		}

		w.Header().Set("Content-Type", "application/x-ndjson")
		if idx < len(f.turns) {
			fmt.Fprint(w, f.turns[idx])
			return
		}
		fmt.Fprint(w, finalTurn("bitti"))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func toolTurn(name, args string) string {
	return fmt.Sprintf(`{"model":"qwen3:8b","message":{"role":"assistant","content":"","tool_calls":[{"id":"c1","function":{"name":%q,"arguments":%s}}]},"done":false}
{"model":"qwen3:8b","message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":10,"eval_count":5}
`, name, args)
}

func finalTurn(text string) string {
	return fmt.Sprintf(`{"model":"qwen3:8b","message":{"role":"assistant","content":%q},"done":false}
{"model":"qwen3:8b","message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":10,"eval_count":5}
`, text)
}

// chatEnv is a complete standalone AMADEUS_HOME: rosters on disk, a workdir,
// and a fake model server. This is the single-binary case the CLI exists for -
// no gateway, no backend, no Electron.
type chatEnv struct {
	home    string
	workDir string
	args    []string
}

func newChatEnv(t *testing.T, ollamaURL string) *chatEnv {
	t.Helper()
	home := t.TempDir()
	workDir := t.TempDir()

	accountsYAML := fmt.Sprintf(`accounts:
  - id: ollama-1
    brand: ollama
    command: ollama
    model: qwen3:8b
    base_url: %s
    local: true
    active: true
`, ollamaURL)
	if err := os.WriteFile(filepath.Join(home, "accounts.yaml"), []byte(accountsYAML), 0o600); err != nil {
		t.Fatalf("accounts.yaml: %v", err)
	}

	agentsYAML := `agents:
  - id: hera
    name: Hera
    brand: ollama
    engine: native
  - id: cli-only
    name: CLI
    brand: ollama
    engine: cli
  - id: bridged
    name: Bridged
    brand: ollama
    engine: bridge
`
	if err := os.WriteFile(filepath.Join(home, "agents.yaml"), []byte(agentsYAML), 0o600); err != nil {
		t.Fatalf("agents.yaml: %v", err)
	}

	return &chatEnv{
		home:    home,
		workDir: workDir,
		args: []string{
			"-agent", "hera",
			"-workdir", workDir,
			"-state-dir", filepath.Join(home, "harness"),
			"-accounts", filepath.Join(home, "accounts.yaml"),
			"-agents", filepath.Join(home, "agents.yaml"),
			"-secrets-dir", filepath.Join(home, "secrets"),
			"-session", "test-1",
			"-no-color",
		},
	}
}

func (e *chatEnv) run(t *testing.T, stdin string, extra ...string) (string, string, error) {
	t.Helper()
	var out, errOut strings.Builder
	err := runChat(context.Background(), append(e.args, extra...), strings.NewReader(stdin), &out, &errOut)
	return out.String(), errOut.String(), err
}

func TestChatRunsAOneShotPrompt(t *testing.T) {
	fake := &fakeOllama{turns: []string{finalTurn("merhaba Ada")}}
	env := newChatEnv(t, fake.start(t))

	out, _, err := env.run(t, "", "-p", "selam")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if !strings.Contains(out, "merhaba Ada") {
		t.Errorf("model cevabı yazılmadı:\n%s", out)
	}
	// The run summary is what tells the user what a turn actually cost.
	if !strings.Contains(out, "tur") {
		t.Errorf("özet satırı yok:\n%s", out)
	}
}

// The whole reason the native engine exists: a live permission prompt, which
// `claude -p` can never produce. The proof is on the filesystem.
func TestChatAsksOnTheTerminalAndThenWritesTheFile(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"a.txt","content":"yeni"}`),
		finalTurn("yazdım"),
	}}
	env := newChatEnv(t, fake.start(t))

	// "1" = bu seferlik.
	out, _, err := env.run(t, "1\n", "-p", "a.txt yaz")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}

	if !strings.Contains(out, "İzin kapsamı") {
		t.Errorf("izin istemi gösterilmedi:\n%s", out)
	}
	data, err := os.ReadFile(filepath.Join(env.workDir, "a.txt"))
	if err != nil {
		t.Fatalf("onaylanan yazma gerçekleşmedi: %v", err)
	}
	if string(data) != "yeni" {
		t.Errorf("dosya içeriği = %q", data)
	}
}

func TestChatDenialLeavesTheFileAlone(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"a.txt","content":"olmamalı"}`),
		finalTurn("peki, başka yol"),
	}}
	env := newChatEnv(t, fake.start(t))

	out, _, err := env.run(t, "4\n", "-p", "a.txt yaz")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.workDir, "a.txt")); !os.IsNotExist(err) {
		t.Error("reddedilen yazma yine de gerçekleşti")
	}
	// A refusal is information the model acts on, not a crash.
	if !strings.Contains(out, "başka yol") {
		t.Errorf("red sonrası döngü devam etmedi:\n%s", out)
	}
}

// Stdin ending mid-question is not consent - `amadeus chat -p ... < /dev/null`
// must refuse rather than proceed.
func TestChatWithNoAnswerAvailableRefuses(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"a.txt","content":"olmamalı"}`),
		finalTurn("tamam"),
	}}
	env := newChatEnv(t, fake.start(t))

	if _, _, err := env.run(t, "", "-p", "a.txt yaz"); err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.workDir, "a.txt")); !os.IsNotExist(err) {
		t.Error("cevapsız istem izin sayıldı")
	}
}

func TestChatReadOnlyToolNeverAsks(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Read", `{"path":"notes.md"}`),
		finalTurn("okudum"),
	}}
	env := newChatEnv(t, fake.start(t))
	if err := os.WriteFile(filepath.Join(env.workDir, "notes.md"), []byte("durum: eski"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	out, _, err := env.run(t, "", "-p", "notes.md oku")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if strings.Contains(out, "İzin kapsamı") {
		t.Errorf("salt okuma aracı için izin istendi:\n%s", out)
	}
	if !strings.Contains(out, "durum: eski") {
		t.Errorf("araç sonucu gösterilmedi:\n%s", out)
	}
}

// pre-approve is what lets a night task run without stopping.
func TestChatPreApprovedSkipsTheQuestion(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"a.txt","content":"yeni"}`),
		finalTurn("yazdım"),
	}}
	env := newChatEnv(t, fake.start(t))

	out, _, err := env.run(t, "", "-p", "a.txt yaz", "-pre-approve", "Write:*")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if strings.Contains(out, "İzin kapsamı") {
		t.Errorf("ön-onaylı imza için soruldu:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(env.workDir, "a.txt")); err != nil {
		t.Errorf("ön-onaylı yazma gerçekleşmedi: %v", err)
	}
}

// An interrupted approval has to survive on disk, which is what makes a CLI
// run resumable from the dashboard (or a later decision) at all.
func TestChatLeavesAPausedSessionOnDiskWhenNobodyAnswers(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("bash", `{"command":"go test ./..."}`),
		finalTurn("tamam"),
	}}
	env := newChatEnv(t, fake.start(t))

	if _, _, err := env.run(t, "", "-p", "testleri çalıştır"); err != nil {
		t.Fatalf("runChat: %v", err)
	}

	// stdin ended, so the gate refused - a real answer, so the file is
	// retired. What must exist either way is the audit line.
	audit := filepath.Join(env.home, "harness", "approvals.jsonl")
	data, err := os.ReadFile(audit)
	if err != nil {
		t.Fatalf("denetim kaydı yazılmadı: %v", err)
	}
	if !strings.Contains(string(data), "Bash:go test") {
		t.Errorf("denetim satırı imzayı taşımıyor:\n%s", data)
	}
}

func TestChatRefusesANonNativeAgent(t *testing.T) {
	env := newChatEnv(t, (&fakeOllama{}).start(t))

	_, _, err := env.run(t, "", "-p", "selam", "-agent", "cli-only")
	if err == nil {
		t.Fatal("cli motorundaki ajan kabul edildi")
	}
	if !strings.Contains(err.Error(), "native") {
		t.Errorf("hata çözümü söylemiyor: %v", err)
	}
}

func TestChatRequiresAnAgent(t *testing.T) {
	var out, errOut strings.Builder
	err := runChat(context.Background(), []string{"-workdir", t.TempDir()},
		strings.NewReader(""), &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "-agent") {
		t.Errorf("err = %v, want -agent zorunlu", err)
	}
}

func TestChatReportsAnEmptyAccountTable(t *testing.T) {
	home := t.TempDir()
	var out, errOut strings.Builder
	err := runChat(context.Background(), []string{
		"-agent", "hera", "-workdir", t.TempDir(),
		"-state-dir", filepath.Join(home, "harness"),
		"-accounts", filepath.Join(home, "yok.yaml"),
		"-agents", filepath.Join(home, "yok-agents.yaml"),
	}, strings.NewReader(""), &out, &errOut)

	if err == nil || !strings.Contains(err.Error(), "hesap") {
		t.Errorf("err = %v, want hesap yüklenmedi hatası", err)
	}
}

// The REPL is what makes the CLI multi-turn: the second prompt has to reach
// the model with the first exchange still in the conversation.
func TestChatREPLCarriesTheConversationForward(t *testing.T) {
	fake := &fakeOllama{turns: []string{finalTurn("birinci"), finalTurn("ikinci")}}
	env := newChatEnv(t, fake.start(t))

	out, _, err := env.run(t, "ilk soru\nikinci soru\n/çık\n")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if !strings.Contains(out, "birinci") || !strings.Contains(out, "ikinci") {
		t.Errorf("iki tur da çalışmadı:\n%s", out)
	}
	if fake.calls != 2 {
		t.Errorf("modele %d istek gitti, want 2", fake.calls)
	}
}

func TestChatREPLCommands(t *testing.T) {
	fake := &fakeOllama{turns: []string{finalTurn("cevap")}}
	env := newChatEnv(t, fake.start(t))

	out, _, err := env.run(t, "/yardım\n/oturum\n/izinler\n/temizle\n/bilinmeyen\n/çık\n")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	for _, want := range []string{
		"/izinler", "oturum test-1", "henüz izin verilmedi",
		"konuşma sıfırlandı", "bilinmeyen komut",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("çıktı %q içermiyor:\n%s", want, out)
		}
	}
	if fake.calls != 0 {
		t.Error("slash komutu modele gönderildi")
	}
}

// EOF closes the session normally: `echo "..." | amadeus chat` is a legitimate
// way to run one prompt.
func TestChatREPLEndsOnEOF(t *testing.T) {
	fake := &fakeOllama{turns: []string{finalTurn("cevap")}}
	env := newChatEnv(t, fake.start(t))

	if _, _, err := env.run(t, "tek soru\n"); err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if fake.calls != 1 {
		t.Errorf("modele %d istek gitti, want 1", fake.calls)
	}
}

func TestChatSessionCommandReportsTheGrantedScope(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"a.txt","content":"x"}`),
		finalTurn("yazdım"),
	}}
	env := newChatEnv(t, fake.start(t))

	// "2" = bu oturum boyunca, so /izinler must then list the signature.
	out, _, err := env.run(t, "a.txt yaz\n2\n/izinler\n/çık\n")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if !strings.Contains(out, "Write:") {
		t.Errorf("verilen izin listelenmedi:\n%s", out)
	}
}

func TestCachePathFor(t *testing.T) {
	if got := cachePathFor("/a/accounts.yaml"); got != "/a/accounts.cache.yaml" {
		t.Errorf("cachePathFor = %q", got)
	}
	if got := cachePathFor("/a/agents"); got != "/a/agents.cache" {
		t.Errorf("uzantısız yol için cachePathFor = %q", got)
	}
}

func TestAmadeusHomeHonorsTheEnvironment(t *testing.T) {
	t.Setenv("AMADEUS_HOME", "/özel/yer")
	if got := amadeusHome(); got != "/özel/yer" {
		t.Errorf("amadeusHome = %q", got)
	}
	t.Setenv("AMADEUS_HOME", "")
	if got := amadeusHome(); !strings.HasSuffix(got, ".amadeus") {
		t.Errorf("varsayılan amadeusHome = %q", got)
	}
}

func TestChatFlagNoProjectInstructions(t *testing.T) {
	var opts chatOptions
	fs := newChatFlags(&opts, &strings.Builder{})
	if err := fs.Parse([]string{"-p", "x"}); err != nil || opts.noProjectInstructions {
		t.Fatalf("default: err=%v opts=%+v", err, opts)
	}
	if err := fs.Parse([]string{"-no-project-instructions"}); err != nil || !opts.noProjectInstructions {
		t.Fatalf("flag: err=%v opts=%+v", err, opts)
	}
}

// The native loop reads the working directory's AGENTS.md and says so in the
// header; -no-project-instructions turns that off.
func TestChatReadsProjectInstructionsUnlessSwitchedOff(t *testing.T) {
	fake := &fakeOllama{}
	env := newChatEnv(t, fake.start(t))
	if err := os.WriteFile(filepath.Join(env.workDir, "AGENTS.md"), []byte("@CLAUDE.md"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.workDir, "CLAUDE.md"), []byte("Kurallar."), 0o600); err != nil {
		t.Fatal(err)
	}

	out, _, err := env.run(t, "", "-p", "selam")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "talimat: AGENTS.md (+CLAUDE.md)") {
		t.Errorf("başlıkta talimat satırı yok:\n%s", out)
	}

	out, _, err = env.run(t, "", "-p", "selam", "-no-project-instructions")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "talimat:") {
		t.Errorf("-no-project-instructions ile talimat satırı çıktı:\n%s", out)
	}
}

// /geri-al (H2.5b) undoes the last turn that changed files through
// Write/Edit; a file changed since (here by Bash) is a conflict that changes
// nothing until "/geri-al zorla".
func TestChatUndoCommand(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"b.txt","content":"modelin\n"}`),
		finalTurn("yazdım"),
		toolTurn("Bash", `{"command":"echo elle > b.txt"}`),
		finalTurn("bash"),
	}}
	env := newChatEnv(t, fake.start(t))
	b := filepath.Join(env.workDir, "b.txt")

	// "1" answers the Bash prompt (bu seferlik).
	out, _, err := env.run(t, "b.txt yaz\nbash çalıştır\n1\n/geri-al\n/geri-al zorla\n/geri-al\n/yardım\n/çık\n",
		"-pre-approve", "Write:*")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	for _, want := range []string{
		"· 1 dosya değişti - /geri-al ile geri alınır",
		"geri alınmadı: 1 dosya o turdan sonra değişmiş, hiçbir dosyaya dokunulmadı",
		"  b.txt (dosya tur sonrasında değişmiş)",
		"yine de geri almak için: /geri-al zorla",
		"geri alındı: 0 dosya geri yazıldı, 1 dosya silindi",
		"  silindi      b.txt",
		"Bash'in yaptıkları (rm, mv, sed -i, git) geri alınmaz",
		"geri alınacak dosya değişikliği yok",
		"/geri-al     son turun Write/Edit",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("çıktı %q içermiyor:\n%s", want, out)
		}
	}
	t.Logf("çıktı:\n%s", out)
	if strings.Count(out, "dosya değişti") != 1 {
		t.Errorf("Bash turu için de dosya satırı basıldı:\n%s", out)
	}
	if _, err := os.Stat(b); !os.IsNotExist(err) {
		t.Errorf("b.txt geri alınmadı: %v", err)
	}
	if fake.calls != 4 {
		t.Errorf("modele %d istek gitti, want 4 (slash komutları gitmez)", fake.calls)
	}
}

// Each REPL prompt is a turn of its own: /geri-al undoes only the last one.
func TestChatUndoTakesOneTurnAtATime(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"bir.txt","content":"1"}`),
		finalTurn("bir"),
		toolTurn("Write", `{"path":"iki.txt","content":"2"}`),
		finalTurn("iki"),
	}}
	env := newChatEnv(t, fake.start(t))
	out, _, err := env.run(t, "bir\niki\n/geri-al\n/çık\n", "-pre-approve", "Write:*")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.workDir, "bir.txt")); err != nil {
		t.Errorf("ilk turun dosyası da geri alındı:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(env.workDir, "iki.txt")); !os.IsNotExist(err) {
		t.Errorf("son tur geri alınmadı:\n%s", out)
	}
}

func TestChatUndoIsOffWithNoHistory(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"b.txt","content":"x"}`),
		finalTurn("yazdım"),
	}}
	env := newChatEnv(t, fake.start(t))
	out, _, err := env.run(t, "yaz\n/geri-al\n/çık\n", "-pre-approve", "Write:*", "-no-history")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if !strings.Contains(out, "geri alma kapalı") || strings.Contains(out, "dosya değişti") {
		t.Errorf("çıktı:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(env.home, "harness", "checkpoints")); !os.IsNotExist(err) {
		t.Errorf("-no-history ile checkpoint dizini oluştu: %v", err)
	}
}
