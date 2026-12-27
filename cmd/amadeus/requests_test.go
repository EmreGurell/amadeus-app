package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness"
	"amadeus/internal/harness/requestlog"
)

func runRequestsCmd(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut strings.Builder
	err := run(context.Background(), append([]string{"requests"}, args...), strings.NewReader(""), &out, &errOut)
	return out.String(), errOut.String(), err
}

// seedRequestLog writes a two-request session: a tool call, then a failure.
func seedRequestLog(t *testing.T) string {
	t.Helper()
	stateDir := filepath.Join(t.TempDir(), "harness")
	store, err := requestlog.Open(filepath.Join(stateDir, requestLogFile))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	system := "Sen Hera'sın.\nsatır 2\nsatır 3\nsatır 4\nsatır 5\nsatır 6\nsatır 7"
	tools := []harness.ToolSchema{
		{Name: "Read", Description: "oku", Parameters: json.RawMessage(`{"type":"object"}`)},
		{Name: "Write", Description: "yaz", Parameters: json.RawMessage(`{"type":"object"}`)},
	}
	first := []harness.Message{{Role: harness.RoleUser, Content: "a.txt oku"}}
	id1, err := store.RecordRequest(ctx, harness.RequestRecord{SessionID: "s1", TurnSeq: 1, Adapter: "ollama-chat", Request: harness.ProviderRequest{
		System: system, Messages: first, Tools: tools, Model: "qwen3:8b", MaxTokens: 2048,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordResponse(ctx, id1, harness.ResponseRecord{OK: true, Retries: 1, Duration: 1200 * time.Millisecond,
		Result: harness.ProviderResult{StopReason: harness.StopToolUse, InputTokens: 120, OutputTokens: 15, CacheReadInputTokens: 40, CacheCreationInputTokens: 8,
			ToolCalls: []harness.ToolCall{{ID: "c1", Name: "Read", Input: json.RawMessage(`{"path":"a.txt"}`)}}}}); err != nil {
		t.Fatal(err)
	}
	second := append(append([]harness.Message(nil), first...),
		harness.Message{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "c1", Name: "Read", Input: json.RawMessage(`{"path":"a.txt"}`)}}},
		harness.Message{Role: harness.RoleTool, Content: "not_found: a.txt", ToolCallID: "c1", ToolName: "Read", IsError: true},
	)
	id2, err := store.RecordRequest(ctx, harness.RequestRecord{SessionID: "s1", TurnSeq: 2, Request: harness.ProviderRequest{
		System: system, Messages: second, Tools: tools, Model: "qwen3:8b", MaxTokens: 2048,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordResponse(ctx, id2, harness.ResponseRecord{Error: "HTTP 503: meşgul\nayrıntı", ErrorClass: "http_503", Retries: 4}); err != nil {
		t.Fatal(err)
	}
	return stateDir
}

func TestRequestsListShowsEveryRequest(t *testing.T) {
	stateDir := seedRequestLog(t)
	out, _, err := runRequestsCmd(t, "list", "-session", "s1", "-state-dir", stateDir)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 {
		t.Fatalf("list = %d satır, want başlık + 2 + özet:\n%s", len(lines), out)
	}
	// Only the answered request counts: 40 / (120 + 40 + 8) = %23.8.
	if want := "oturum: 2 istek, giriş 120, önbellek okuma/yazma 40/8, isabet oranı %23.8"; lines[3] != want {
		t.Errorf("özet = %q, want %q", lines[3], want)
	}
	for _, want := range []string{"SEQ", "ADAPTÖR", "MODEL", "MESAJ", "YENİDEN", "DURUM"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("başlıkta %q yok: %s", want, lines[0])
		}
	}
	f1, f2 := strings.Fields(lines[1]), strings.Fields(lines[2])
	// SEQ TUR TARİH SAAT ADAPTÖR MODEL MESAJ GİRİŞ ÇIKIŞ ÖNBELLEK YENİDEN SÜRE DURUM
	if f1[0] != "1" || f1[1] != "1" || f1[4] != "ollama-chat" || f1[5] != "qwen3:8b" || f1[6] != "1" || f1[7] != "120" || f1[8] != "15" || f1[9] != "40/8" || f1[10] != "1" || f1[11] != "1.2s" || f1[12] != "tool_use" {
		t.Errorf("satır 1 = %q", lines[1])
	}
	// The second request carries no adapter, like a row written before H2.1b.
	if f2[0] != "2" || f2[4] != "-" || f2[6] != "3" || f2[10] != "4" || !strings.Contains(lines[2], "hata (http_503): HTTP 503: meşgul") || strings.Contains(lines[2], "ayrıntı") {
		t.Errorf("satır 2 = %q", lines[2])
	}
}

func TestRequestsShowSummarizesTheRebuiltRequest(t *testing.T) {
	stateDir := seedRequestLog(t)
	out, _, err := runRequestsCmd(t, "show", "-session", "s1", "-seq", "2", "-state-dir", stateDir)
	if err != nil {
		t.Fatalf("show: %v", err)
	}
	for _, want := range []string{
		"oturum s1, istek 2",
		"adaptör: -",
		"model: qwen3:8b  max_tokens: 2048",
		"sistem prompt'u (", "| Sen Hera'sın.", "| satır 5", "... (2 satır daha)",
		"araçlar (2): Read, Write",
		"mesajlar (3):",
		"user", "-> Read", "(Read) hata",
		"yanıt: hata (http_503), 4 yeniden deneme: HTTP 503: meşgul",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("çıktıda %q yok:\n%s", want, out)
		}
	}
	if strings.Contains(out, "satır 6") {
		t.Errorf("sistem prompt'u kısaltılmadı:\n%s", out)
	}

	out, _, err = runRequestsCmd(t, "show", "-session", "s1", "-seq", "1", "-state-dir", stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "adaptör: ollama-chat\n") {
		t.Errorf("adaptör satırı yok:\n%s", out)
	}
	if !strings.Contains(out, "yanıt: tool_use, 1 araç çağrısı, token giriş/çıkış 120/15, önbellek o/y 40/8, 1 yeniden deneme, 1.2s") {
		t.Errorf("başarılı yanıt özeti yok:\n%s", out)
	}
}

func TestRequestsShowJSONIsTheProviderRequest(t *testing.T) {
	stateDir := seedRequestLog(t)
	out, _, err := runRequestsCmd(t, "show", "-session", "s1", "-seq", "2", "-json", "-state-dir", stateDir)
	if err != nil {
		t.Fatalf("show -json: %v", err)
	}
	var got harness.ProviderRequest
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("JSON çözülemedi: %v\n%s", err, out)
	}
	if got.Model != "qwen3:8b" || got.MaxTokens != 2048 || len(got.Messages) != 3 || len(got.Tools) != 2 || !strings.HasPrefix(got.System, "Sen Hera'sın.") {
		t.Fatalf("JSON = %+v", got)
	}
	if got.Messages[2].Content != "not_found: a.txt" || !got.Messages[2].IsError {
		t.Fatalf("araç sonucu = %+v", got.Messages[2])
	}
}

func TestRequestsErrorsAreReadable(t *testing.T) {
	stateDir := seedRequestLog(t)
	missing := filepath.Join(t.TempDir(), "bos")
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"list", "-state-dir", stateDir}, "-session zorunlu"},
		{[]string{"show", "-session", "s1", "-state-dir", stateDir}, "-seq (>= 1) zorunlu"},
		{[]string{"list", "-session", "yok", "-state-dir", stateDir}, `"yok" oturumuna ait istek yok`},
		{[]string{"show", "-session", "s1", "-seq", "7", "-state-dir", stateDir}, "7. istek yok (1-2 arası var)"},
		{[]string{"list", "-session", "s1", "-state-dir", missing}, "istek günlüğü yok"},
		{[]string{"nope"}, "bilinmeyen requests komutu"},
	}
	for _, tc := range cases {
		_, _, err := runRequestsCmd(t, tc.args...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: hata = %v, want %q", tc.args, err, tc.want)
		}
	}
	// A wrong -state-dir must not leave an empty database behind.
	if _, err := os.Stat(filepath.Join(missing, requestLogFile)); !os.IsNotExist(err) {
		t.Errorf("okuma komutu dosya oluşturdu: %v", err)
	}
	out, _, err := runRequestsCmd(t)
	if err != nil || !strings.Contains(out, "requests list") {
		t.Errorf("yardım = %q, %v", out, err)
	}
}

// The CLI wiring end to end: `amadeus chat` writes requests.db under
// -state-dir, and `amadeus requests` reads back what it sent.
func TestChatRecordsRequestsReadableByRequestsCommand(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Read", `{"path":"yok.txt"}`),
		finalTurn("dosya yok"),
	}}
	env := newChatEnv(t, fake.start(t))
	if _, _, err := env.run(t, "", "-p", "yok.txt oku"); err != nil {
		t.Fatalf("runChat: %v", err)
	}
	stateDir := filepath.Join(env.home, "harness")

	out, _, err := runRequestsCmd(t, "list", "-session", "test-1", "-state-dir", stateDir)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	// Header, one line per request, and the session summary line.
	if n := len(strings.Split(strings.TrimSpace(out), "\n")); n != 4 {
		t.Fatalf("chat 2 istek göndermeliydi, günlükte %d satır:\n%s", n-2, out)
	}
	// The engine built the provider through the registry; the loop recorded
	// the adapter that served each request (H2.1b).
	if strings.Count(out, "ollama-chat") != 2 {
		t.Fatalf("her istek ollama-chat adaptörüyle kaydedilmeliydi:\n%s", out)
	}

	out, _, err = runRequestsCmd(t, "show", "-session", "test-1", "-seq", "2", "-json", "-state-dir", stateDir)
	if err != nil {
		t.Fatalf("show: %v", err)
	}
	var got harness.ProviderRequest
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.Model != "qwen3:8b" || len(got.Messages) != 3 || got.Messages[0].Content != "yok.txt oku" || got.Messages[2].Role != harness.RoleTool || len(got.Tools) == 0 {
		t.Fatalf("yeniden kurulan istek = %+v", got)
	}
	info, err := os.Stat(filepath.Join(stateDir, requestLogFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("requests.db izni = %v, %v", info, err)
	}
}

// -no-history promises no record of the conversation. The request log holds
// the prompt and the system prompt in full, so the flag must keep it shut.
func TestNoHistoryLeavesNoRequestLog(t *testing.T) {
	fake := &fakeOllama{turns: []string{finalTurn("tamam")}}
	env := newChatEnv(t, fake.start(t))
	if _, _, err := env.run(t, "", "-no-history", "-p", "gizli soru"); err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.home, "harness", requestLogFile)); !os.IsNotExist(err) {
		t.Fatalf("-no-history ile requests.db oluştu (err=%v)", err)
	}
}

func TestCacheHitRate(t *testing.T) {
	for _, tc := range []struct {
		input, read, created int
		want                 string
	}{
		{0, 0, 0, "-"},
		{100, 0, 0, "%0.0"},
		{10, 900, 90, "%90.0"},
		{0, 50, 0, "%100.0"},
	} {
		if got := cacheHitRate(tc.input, tc.read, tc.created); got != tc.want {
			t.Errorf("cacheHitRate(%d,%d,%d) = %q, want %q", tc.input, tc.read, tc.created, got, tc.want)
		}
	}
}
