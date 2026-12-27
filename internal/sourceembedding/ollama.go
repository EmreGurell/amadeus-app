package sourceembedding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/modelcatalog"
)

const (
	MaxInputChars         = 4000
	embedTimeout          = 60 * time.Second
	maxEmbedResponseBytes = 8 << 20
)

var (
	ErrEmbeddingUnsupported = errors.New("Seçili model embedding desteklemiyor.")
	ErrEmbeddingUnavailable = errors.New("Anlam aramasına şu an ulaşılamıyor.")
	ErrEmbeddingTimeout     = errors.New("Ollama zaman aşımına uğradı")
	ErrInvalidEmbeddings    = errors.New("Embedding yanıtının sayısı veya boyutu geçersiz.")
)

type Embedder interface {
	Embed(context.Context, accounts.Account, string, []string) ([][]float64, error)
}
type OllamaClient struct{ client *http.Client }

func NewOllamaClient(client *http.Client) *OllamaClient {
	if client == nil {
		client = &http.Client{}
	}
	return &OllamaClient{client: client}
}

func (c *OllamaClient) Embed(ctx context.Context, account accounts.Account, model string, input []string) ([][]float64, error) {
	ctx, cancel := context.WithTimeout(ctx, embedTimeout)
	defer cancel()
	req, err := embeddingRequest(ctx, account, model, input)
	if err != nil {
		return nil, ErrEmbeddingUnavailable
	}
	response, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, ErrEmbeddingUnavailable
	}
	defer response.Body.Close()
	return decodeEmbeddings(response, len(input))
}

func embeddingRequest(ctx context.Context, account accounts.Account, model string, input []string) (*http.Request, error) {
	texts := make([]string, len(input))
	for i, text := range input {
		runes := []rune(text)
		texts[i] = string(runes[:min(len(runes), MaxInputChars)])
	}
	body, err := json.Marshal(struct {
		Model    string   `json:"model"`
		Input    []string `json:"input"`
		Truncate bool     `json:"truncate"`
	}{Model: model, Input: texts, Truncate: true})
	if err != nil {
		return nil, err
	}
	baseURL := strings.TrimRight(account.BaseURL, "/")
	if baseURL == "" {
		baseURL = modelcatalog.OllamaBaseURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/embed", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return req, nil
}

func decodeEmbeddings(response *http.Response, count int) ([][]float64, error) {
	var reply struct {
		Embeddings [][]float64 `json:"embeddings"`
		Error      string      `json:"error"`
	}
	err := json.NewDecoder(io.LimitReader(response.Body, maxEmbedResponseBytes)).Decode(&reply)
	if response.StatusCode == http.StatusBadRequest && embeddingUnsupported(reply.Error) {
		return nil, ErrEmbeddingUnsupported
	}
	if response.StatusCode != http.StatusOK {
		return nil, ErrEmbeddingUnavailable
	}
	if err != nil || validateEmbeddings(reply.Embeddings, count) != nil {
		return nil, ErrInvalidEmbeddings
	}
	return reply.Embeddings, nil
}

func embeddingUnsupported(message string) bool {
	message = strings.ToLower(message)
	return (strings.Contains(message, "embed") || strings.Contains(message, "gömme")) &&
		(strings.Contains(message, "not support") || strings.Contains(message, "doesn't support") || strings.Contains(message, "unsupported") || strings.Contains(message, "desteklemiyor"))
}

func validateEmbeddings(vectors [][]float64, count int) error {
	if len(vectors) != count || count == 0 || len(vectors[0]) == 0 {
		return ErrInvalidEmbeddings
	}
	dim := len(vectors[0])
	for _, vector := range vectors {
		if len(vector) != dim {
			return ErrInvalidEmbeddings
		}
		nonzero := false
		for _, value := range vector {
			if math.IsNaN(value) || math.IsInf(value, 0) {
				return ErrInvalidEmbeddings
			}
			nonzero = nonzero || value != 0
		}
		if !nonzero {
			return ErrInvalidEmbeddings
		}
	}
	return nil
}
