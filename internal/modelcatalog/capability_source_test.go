package modelcatalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/harness/modelcaps"
)

var (
	_ modelcaps.Source  = OllamaSource{}
	_ modelcaps.Source  = CatalogSource{}
	_ ImageInputCatalog = (*Catalog)(nil)
)

func TestOllamaSource(t *testing.T) {
	resetOllamaImageInputCache()
	t.Cleanup(resetOllamaImageInputCache)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, 256)
		n, _ := r.Body.Read(body)
		switch string(body[:n]) {
		case `{"model":"llava"}`:
			w.Write([]byte(`{"capabilities":["completion","vision"]}`))
		case `{"model":"qwen"}`:
			w.Write([]byte(`{"capabilities":["completion","tools"]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	s := OllamaSource{BaseURL: srv.URL, Client: srv.Client()}
	for model, want := range map[string]modelcaps.Support{"llava": modelcaps.Yes, "qwen": modelcaps.No} {
		got, err := s.Capabilities(context.Background(), model)
		if err != nil || got.ImageInput != want || got.Known() != modelcaps.FieldImageInput {
			t.Errorf("%s = %+v, %v", model, got, err)
		}
	}
	got, err := s.Capabilities(context.Background(), "yok")
	const want = "Ollama modelinin görsel yeteneği okunamadı, bilinmiyor sayılıyor: Ollama model yetenekleri doğrulanamadı (yok): HTTP 404"
	if err == nil || err.Error() != want || got.Known() != 0 {
		t.Errorf("missing model = %+v, %v", got, err)
	}
}

type deadlineCatalog struct {
	answer *bool
	left   time.Duration
}

func (c *deadlineCatalog) ImageInput(ctx context.Context, _ accounts.Account, _ string) *bool {
	if d, ok := ctx.Deadline(); ok {
		c.left = time.Until(d)
	}
	return c.answer
}

func TestCatalogSource(t *testing.T) {
	for _, tc := range []struct {
		answer *bool
		want   modelcaps.Support
	}{{nil, modelcaps.Unknown}, {ptr(false), modelcaps.No}, {ptr(true), modelcaps.Yes}} {
		c := &deadlineCatalog{answer: tc.answer}
		got, err := CatalogSource{Catalog: c}.Capabilities(context.Background(), "m")
		if err != nil || got.ImageInput != tc.want {
			t.Errorf("= %+v, %v, want %v", got, err, tc.want)
		}
		if c.left <= 0 || c.left > catalogSourceTimeout {
			t.Errorf("deadline %v, want within %v", c.left, catalogSourceTimeout)
		}
	}
}
