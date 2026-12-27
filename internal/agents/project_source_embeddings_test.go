package agents

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type embeddingTransport func(*http.Request) (*http.Response, error)

func (f embeddingTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
func embeddingReply(body string) *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}
}

func TestSourceEmbeddingSettingsPreserveSummaryAndProfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user-profile.json")
	store := NewUserProfileStore(path)
	if setting, err := store.LoadEmbeddingModel(); err != nil || setting != nil {
		t.Fatal("embedding must start disabled")
	}
	if err := store.SaveSummaryModel(&SourceSummaryModel{AccountID: "chat", Model: "qwen"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveEmbeddingModel(&SourceEmbeddingModel{AccountID: "local", Model: "bge-m3"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(UserProfile{Nickname: "Example"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveSummaryModel(nil); err != nil {
		t.Fatal(err)
	}
	model, err := store.LoadEmbeddingModel()
	if err != nil || model == nil || model.Model != "bge-m3" {
		t.Fatal("profile or summary write lost embedding setting")
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("settings must be private")
	}
	if err := store.SaveEmbeddingModel(nil); err != nil {
		t.Fatal(err)
	}
	if profile, err := store.Load(); err != nil || profile.Nickname != "Example" {
		t.Fatal("embedding clear changed profile")
	}
}

func TestSourceEmbeddingBackendClientEndpoints(t *testing.T) {
	client := NewProjectInstructionsClient("https://dashboard.invalid/", "test")
	var methods []string
	client.client = &http.Client{Transport: embeddingTransport(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "Bearer test" {
			t.Fatal("missing auth")
		}
		methods = append(methods, req.Method+" "+req.URL.Path)
		switch req.URL.Path {
		case "/project-source-embeddings/pending":
			if req.URL.Query().Get("model_key") != "ollama:bge-m3" || req.URL.Query().Get("limit") != "16" {
				t.Fatal("pending params")
			}
			return embeddingReply(`[{"chunk_id":7,"text":"Document"}]`), nil
		case "/project-source-embeddings/stats":
			return embeddingReply(`{"indexed":1,"total":2}`), nil
		case "/project-source-embeddings":
			if req.Method == http.MethodPut {
				var body struct {
					ModelKey string                `json:"model_key"`
					Items    []SourceEmbeddingItem `json:"items"`
				}
				if json.NewDecoder(req.Body).Decode(&body) != nil || body.ModelKey != "ollama:bge-m3" || len(body.Items) != 1 || body.Items[0].ChunkID != 7 {
					t.Fatal("write body")
				}
			} else if !req.URL.Query().Has("except_model_key") {
				t.Fatal("delete key must be explicit even on disable")
			}
			return embeddingReply(`{"status":"ok"}`), nil
		}
		return nil, errors.New("unexpected endpoint")
	})}
	ctx := context.Background()
	pending, err := client.PendingEmbeddings(ctx, "ollama:bge-m3", 16)
	if err != nil || len(pending) != 1 {
		t.Fatal("pending failed")
	}
	if err := client.SetEmbeddings(ctx, "ollama:bge-m3", []SourceEmbeddingItem{{ChunkID: 7, Vector: []float64{1, 0}}}); err != nil {
		t.Fatal(err)
	}
	if stats, err := client.EmbeddingStats(ctx, "ollama:bge-m3"); err != nil || stats.Indexed != 1 || stats.Total != 2 {
		t.Fatal("stats failed")
	}
	for _, key := range []string{"ollama:bge-m3", ""} {
		if err := client.DeleteEmbeddings(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	if len(methods) != 5 {
		t.Fatal("incorrect call count")
	}
}

type queryEmbeddingStub struct {
	configured bool
	err        error
	deadline   time.Duration
	calls      int
}

func (s *queryEmbeddingStub) EmbeddingConfigured() bool { return s.configured }
func (s *queryEmbeddingStub) EmbedQuery(ctx context.Context, _ string) ([]float64, string, error) {
	s.calls++
	deadline, _ := ctx.Deadline()
	s.deadline = time.Until(deadline)
	return []float64{1, 0}, "ollama:bge-m3", s.err
}

func TestSourceEmbeddingSearchPostAndKeywordFallback(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configured bool
		embedErr   error
		postMode   string
		postStatus int
		method     string
	}{
		{"hybrid", true, nil, "hybrid", 200, "POST"},
		{"not indexed", true, nil, "keyword", 200, "POST"},
		{"Ollama down", true, errors.New("offline"), "", 0, "GET"},
		{"disabled", false, nil, "", 0, "GET"},
		{"backend post failure", true, nil, "", 503, "GET"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := NewProjectInstructionsClient("https://dashboard.invalid", "")
			embedder := &queryEmbeddingStub{configured: tc.configured, err: tc.embedErr}
			client.SetSourceQueryEmbedder(embedder)
			var method string
			client.client = &http.Client{Transport: embeddingTransport(func(req *http.Request) (*http.Response, error) {
				method = req.Method
				if req.URL.Path != "/chat-projects/9/sources/search" {
					t.Fatal("project boundary")
				}
				if method == "POST" {
					var body struct {
						Q        string    `json:"q"`
						Vector   []float64 `json:"vector"`
						ModelKey string    `json:"model_key"`
					}
					if json.NewDecoder(req.Body).Decode(&body) != nil || body.Q != "meeting" || len(body.Vector) != 2 || body.ModelKey != "ollama:bge-m3" {
						t.Fatal("hybrid payload")
					}
					reply := embeddingReply(`{"results":[],"mode":"` + tc.postMode + `"}`)
					reply.StatusCode = tc.postStatus
					return reply, nil
				}
				if req.URL.Query().Get("q") != "meeting" {
					t.Fatal("keyword params")
				}
				return embeddingReply(`[]`), nil
			})}
			response, configured, err := client.SearchWithMode(context.Background(), 9, "meeting", 5)
			if err != nil || configured != tc.configured || method != tc.method {
				t.Fatalf("search = %v %v %v", configured, method, err)
			}
			if method == "GET" && response.Mode != "keyword" {
				t.Fatal("fallback mode")
			}
			if configured && (embedder.deadline <= 0 || embedder.deadline > 4*time.Second) {
				t.Fatal("query embedding deadline")
			}
			if !configured && embedder.calls != 0 {
				t.Fatal("disabled generated vectors")
			}
		})
	}
}
