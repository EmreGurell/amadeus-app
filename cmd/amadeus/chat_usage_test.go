package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
)

func readUsage(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("kullanım dosyası yok: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("kullanım dosyası JSON değil: %v\n%s", err, data)
	}
	return got
}

func TestChatFlagsParse(t *testing.T) {
	var opts chatOptions
	fs := newChatFlags(&opts, &strings.Builder{})
	if err := fs.Parse([]string{"-approval-mode", "full_auto", "-usage-out", "/tmp/x/usage.json", "-p", "selam"}); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if opts.approvalMode != "full_auto" || opts.usageOut != "/tmp/x/usage.json" {
		t.Errorf("opts = %+v", opts)
	}
}

func TestChatUsageOutWritesTheSummary(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Read", `{"path":"notes.md"}`),
		finalTurn("okudum"),
	}}
	env := newChatEnv(t, fake.start(t))
	if err := os.WriteFile(filepath.Join(env.workDir, "notes.md"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Intermediate directories must be created.
	path := filepath.Join(t.TempDir(), "logs", "agent", "usage.json")

	if _, _, err := env.run(t, "", "-p", "oku", "-usage-out", path); err != nil {
		t.Fatalf("runChat: %v", err)
	}
	got := readUsage(t, path)

	want := map[string]any{
		"schema_version": float64(2),
		"session_id":     "test-1",
		"agent_id":       "hera",
		"account_id":     "ollama-1",
		"engine":         "native",
		"model":          "qwen3:8b",
		"stop_reason":    "end_turn",
		"turns":          float64(2),
		"tool_calls":     float64(1),
		"input_tokens":   float64(20),
		"output_tokens":  float64(10),
		// Ollama has no prompt cache: the v2 keys are present and 0.
		"cache_read_input_tokens":     float64(0),
		"cache_creation_input_tokens": float64(0),
		"error":                       "",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v (%T), want %v", k, got[k], got[k], v)
		}
	}
	// Ollama never prices a run: the key must be present and null, not absent.
	if v, ok := got["cost_usd"]; !ok || v != nil {
		t.Errorf("cost_usd = %v (present=%v), want null", v, ok)
	}
	if d, ok := got["duration_ms"].(float64); !ok || d < 0 {
		t.Errorf("duration_ms = %v", got["duration_ms"])
	}
	for _, absent := range []string{"cache_read_tokens", "cache_write_tokens"} {
		if _, ok := got[absent]; ok {
			t.Errorf("%s yazılmamalı: v2 alan adları cache_*_input_tokens", absent)
		}
	}

	left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".usage-*"))
	if len(left) != 0 {
		t.Errorf("geçici dosya kaldı: %v", left)
	}
}

// A model server that errors out is the failed-turn case: the file must still
// appear, carry the error, and the process must exit non-zero.
func TestChatUsageOutIsWrittenWhenTheTurnFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "model patladı", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	env := newChatEnv(t, srv.URL)
	path := filepath.Join(t.TempDir(), "usage.json")

	out, _, err := env.run(t, "", "-p", "selam", "-usage-out", path)
	if err == nil {
		t.Fatal("hatalı tur sıfır çıkış koduyla bitti (err == nil)")
	}
	var silent errSilent
	if !errors.As(err, &silent) {
		t.Errorf("hata ekrana yazıldıktan sonra tekrar basılmamalı (errSilent): %T", err)
	}
	if !strings.Contains(out, "model patladı") {
		t.Errorf("hata ekrana yazılmadı:\n%s", out)
	}

	got := readUsage(t, path)
	if got["stop_reason"] != "error" {
		t.Errorf("stop_reason = %v, want error", got["stop_reason"])
	}
	if msg, _ := got["error"].(string); msg == "" {
		t.Error("error alanı boş")
	}
	if got["engine"] != "native" || got["agent_id"] != "hera" {
		t.Errorf("kimlik alanları eksik: %v", got)
	}
}

func TestChatOneShotFailureExitsNonZeroWithoutUsageOut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "model patladı", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	env := newChatEnv(t, srv.URL)

	if _, _, err := env.run(t, "", "-p", "selam"); err == nil {
		t.Fatal("-p hatalı turda err == nil döndü")
	}
}

// The REPL must keep its old behaviour: one failed turn does not end the
// session or change the exit status.
func TestChatREPLSurvivesAFailedTurn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "model patladı", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	env := newChatEnv(t, srv.URL)

	out, _, err := env.run(t, "selam\n/çık\n")
	if err != nil {
		t.Fatalf("REPL hatalı turdan sonra hata döndü: %v", err)
	}
	if !strings.Contains(out, "model patladı") {
		t.Errorf("hata gösterilmedi:\n%s", out)
	}
}

func TestChatRejectsAnInvalidApprovalMode(t *testing.T) {
	env := newChatEnv(t, (&fakeOllama{}).start(t))

	_, _, err := env.run(t, "", "-p", "selam", "-approval-mode", "yolo")
	if err == nil {
		t.Fatal("geçersiz onay modu kabul edildi")
	}
	if !strings.Contains(err.Error(), "yolo") || !strings.Contains(err.Error(), "full_auto") {
		t.Errorf("hata değeri ve geçerli seçenekleri söylemiyor: %v", err)
	}
}

func TestChatUsageOutNeedsAPrompt(t *testing.T) {
	env := newChatEnv(t, (&fakeOllama{}).start(t))

	_, _, err := env.run(t, "", "-usage-out", filepath.Join(t.TempDir(), "u.json"))
	if err == nil || !strings.Contains(err.Error(), "-p") {
		t.Errorf("err = %v, want -p gerektiren hata", err)
	}
}

func TestChatBridgeEngineRejectsUsageOutAndApprovalMode(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"usage-out", []string{"-usage-out", filepath.Join(t.TempDir(), "u.json")}, "-usage-out"},
		{"approval-mode", []string{"-approval-mode", "full_auto"}, "-approval-mode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newChatEnv(t, (&fakeOllama{}).start(t))
			args := append([]string{"-p", "selam", "-agent", "bridged"}, tc.args...)

			_, _, err := env.run(t, "", args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "köprü") {
				t.Errorf("err = %v, want köprü motorunda %s hatası", err, tc.want)
			}
		})
	}
}

// full_auto is what lets the benchmark run unattended: the write goes through
// with no question and no stdin.
func TestChatFullAutoWritesWithoutAsking(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"a.txt","content":"yeni"}`),
		finalTurn("yazdım"),
	}}
	env := newChatEnv(t, fake.start(t))

	out, _, err := env.run(t, "", "-p", "a.txt yaz", "-approval-mode", "full_auto")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if strings.Contains(out, "İzin kapsamı") {
		t.Errorf("full_auto modunda soru soruldu:\n%s", out)
	}
	data, err := os.ReadFile(filepath.Join(env.workDir, "a.txt"))
	if err != nil || string(data) != "yeni" {
		t.Errorf("yazma gerçekleşmedi: %v %q", err, data)
	}
}

// Without the flag nothing changes: the agent's own (ask) policy still asks.
func TestChatWithoutApprovalModeStillAsks(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"a.txt","content":"olmamalı"}`),
		finalTurn("tamam"),
	}}
	env := newChatEnv(t, fake.start(t))

	out, _, err := env.run(t, "", "-p", "a.txt yaz")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if !strings.Contains(out, "İzin kapsamı") {
		t.Errorf("bayraksız çalıştırmada soru sorulmadı:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(env.workDir, "a.txt")); !os.IsNotExist(err) {
		t.Error("cevapsız istem izin sayıldı")
	}
}

// The v2 cache counters travel from the loop's result into the file unchanged,
// and input_tokens keeps its meaning (the uncached part only).
func TestUsageReportCarriesCacheCounters(t *testing.T) {
	res := harness.RunResult{
		StopReason: "end_turn", Turns: 3, ToolCalls: 2,
		InputTokens: 40, OutputTokens: 300,
		CacheReadInputTokens: 25000, CacheCreationInputTokens: 4100,
		ProviderRetries: 3,
	}
	r := newUsageReport(&chatOptions{sessionID: "s"}, agents.Agent{ID: "a"}, accounts.Account{ID: "acc"},
		agents.EngineMode("native"), "claude-haiku-5-5", &turnReport{res: res, duration: time.Second})
	path := filepath.Join(t.TempDir(), "usage.json")
	if err := writeUsageReport(path, r); err != nil {
		t.Fatal(err)
	}
	got := readUsage(t, path)
	for k, v := range map[string]any{
		"schema_version":              float64(2),
		"input_tokens":                float64(40),
		"output_tokens":               float64(300),
		"cache_read_input_tokens":     float64(25000),
		"cache_creation_input_tokens": float64(4100),
		// H2.10: added within schema 2, not a version bump.
		"provider_retries": float64(3),
	} {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	if v, ok := got["cost_usd"]; !ok || v != nil {
		t.Errorf("cost_usd = %v (present=%v), want null: fiyat Go'da hesaplanmaz", v, ok)
	}
}
