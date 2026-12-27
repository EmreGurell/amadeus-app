//go:build live

// H2.9a-2 against a real Ollama with a text-only model: a conversation holding
// an image reference (left by a model that saw it) goes to a model that does
// not see. The image must become a placeholder line, and the request must
// succeed. Run with:
//
//	go test -tags live ./internal/harness/provider/ollama/ -run TestLiveImageReference -v
package ollama

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness"
	"amadeus/internal/harness/mediastore"
	"amadeus/internal/harness/tools"
	"amadeus/internal/modelcatalog"
)

// bodyTap keeps every request body the adapter sends.
type bodyTap struct{ bodies [][]byte }

func (b *bodyTap) RoundTrip(r *http.Request) (*http.Response, error) {
	data, _ := io.ReadAll(r.Body)
	b.bodies = append(b.bodies, data)
	r.Body = io.NopCloser(bytes.NewReader(data))
	return http.DefaultTransport.RoundTrip(r)
}

func TestLiveImageReferenceToATextOnlyModel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	vision, err := modelcatalog.OllamaImageInput(ctx, nil, DefaultBaseURL, liveModel)
	if err != nil {
		t.Fatalf("/api/show: %v", err)
	}
	t.Logf("%s görsel girdi: %v", liveModel, vision)
	if vision {
		t.Skip("model sees images; this test is for a text-only model")
	}

	media, err := mediastore.Open(filepath.Join(t.TempDir(), "media"))
	if err != nil {
		t.Fatal(err)
	}
	pic := []byte("\x89PNG\r\n\x1a\nnot-really-a-png-but-bytes-to-find")
	digest, err := media.PutMedia(pic)
	if err != nil {
		t.Fatal(err)
	}
	saved := []harness.Message{
		{Role: harness.RoleUser, Content: "ekran görüntüsüne bak"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "c1", Name: tools.ToolReadMediaFile, Input: json.RawMessage(`{"path":"ekran.png"}`)}}},
		{Role: harness.RoleTool, ToolCallID: "c1", ToolName: tools.ToolReadMediaFile, Content: "ekran.png: PNG görsel, 800×600 piksel, 40 KiB",
			Media: []harness.MediaRef{{MIME: "image/png", SHA256: digest, Width: 800, Height: 600, Bytes: len(pic), Name: "ekran.png"}}},
		{Role: harness.RoleAssistant, Content: "Görüntüye baktım."},
	}

	tap := &bodyTap{}
	prov := New(WithHTTPClient(&http.Client{Transport: tap, Timeout: 5 * time.Minute}), WithThinking(false))
	l, err := harness.New(prov, tools.NewRegistry(), harness.WithModel(liveModel), harness.WithMaxTokens(200),
		harness.WithMediaStore(media),
		harness.WithImageInputFunc(func() bool { return vision }))
	if err != nil {
		t.Fatal(err)
	}
	res, err := l.Run(ctx, harness.RunRequest{Prompt: "Önceki araç sonucunda hangi dosya vardı? Tek kısa cümleyle yanıtla.", Messages: saved}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(tap.bodies) != 1 {
		t.Fatalf("%d requests", len(tap.bodies))
	}
	body := string(tap.bodies[0])
	if strings.Contains(body, base64.StdEncoding.EncodeToString(pic)) || strings.Contains(body, `"images"`) {
		t.Fatal("an image reached a text-only model")
	}
	if !strings.Contains(body, "görsel bu modele verilmedi, model görsel girdiyi desteklemiyor: ekran.png 800x600") {
		t.Fatalf("placeholder missing: %.500s", body)
	}
	t.Logf("yanıt: %q (%d giriş, %d çıkış token)", res.Messages[len(res.Messages)-1].Content, res.InputTokens, res.OutputTokens)
}
