package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const sourceQueryEmbeddingTimeout = 4 * time.Second

type PendingSourceEmbedding struct {
	ChunkID int    `json:"chunk_id"`
	Text    string `json:"text"`
}

type SourceEmbeddingItem struct {
	ChunkID int       `json:"chunk_id"`
	Vector  []float64 `json:"vector"`
}

type SourceEmbeddingProgress struct {
	Indexed int `json:"indexed"`
	Total   int `json:"total"`
}

func (c *ProjectInstructionsClient) PendingEmbeddings(ctx context.Context, modelKey string, limit int) ([]PendingSourceEmbedding, error) {
	var pending []PendingSourceEmbedding
	params := url.Values{"model_key": {modelKey}, "limit": {strconv.Itoa(limit)}}
	err := c.getProjectSourceJSON(ctx, "/project-source-embeddings/pending", params, &pending)
	if err == nil && pending == nil {
		err = ErrProjectSourcesUnavailable
	}
	return pending, err
}

func (c *ProjectInstructionsClient) SetEmbeddings(ctx context.Context, modelKey string, items []SourceEmbeddingItem) error {
	body, err := json.Marshal(struct {
		ModelKey string                `json:"model_key"`
		Items    []SourceEmbeddingItem `json:"items"`
	}{ModelKey: modelKey, Items: items})
	if err != nil {
		return err
	}
	return c.projectSourceJSON(ctx, http.MethodPut, "/project-source-embeddings", nil, bytes.NewReader(body), nil)
}

func (c *ProjectInstructionsClient) EmbeddingStats(ctx context.Context, modelKey string) (*SourceEmbeddingProgress, error) {
	var progress SourceEmbeddingProgress
	err := c.getProjectSourceJSON(ctx, "/project-source-embeddings/stats", url.Values{"model_key": {modelKey}}, &progress)
	return &progress, err
}

func (c *ProjectInstructionsClient) DeleteEmbeddings(ctx context.Context, exceptModelKey string) error {
	return c.projectSourceJSON(ctx, http.MethodDelete, "/project-source-embeddings", url.Values{"except_model_key": {exceptModelKey}}, nil, nil)
}

type SourceQueryEmbedder interface {
	EmbeddingConfigured() bool
	EmbedQuery(context.Context, string) ([]float64, string, error)
}

type ProjectSourceSearchResponse struct {
	Results []ProjectSourceSearchHit `json:"results"`
	Mode    string                   `json:"mode"`
}

// SetSourceQueryEmbedder is wired once before the shared client starts serving.
func (c *ProjectInstructionsClient) SetSourceQueryEmbedder(embedder SourceQueryEmbedder) {
	c.queryEmbedder = embedder
}

func (c *ProjectInstructionsClient) SearchWithMode(ctx context.Context, projectID int, query string, limit int) (ProjectSourceSearchResponse, bool, error) {
	configured := c.queryEmbedder != nil && c.queryEmbedder.EmbeddingConfigured()
	if configured {
		embedCtx, cancel := context.WithTimeout(ctx, sourceQueryEmbeddingTimeout)
		vector, modelKey, err := c.queryEmbedder.EmbedQuery(embedCtx, query)
		cancel()
		if err == nil {
			response, err := c.searchHybrid(ctx, projectID, query, limit, vector, modelKey)
			if err == nil {
				return response, true, nil
			}
		}
	}
	hits, err := c.Search(ctx, projectID, query, limit)
	return ProjectSourceSearchResponse{Results: hits, Mode: "keyword"}, configured, err
}

func (c *ProjectInstructionsClient) searchHybrid(ctx context.Context, projectID int, query string, limit int, vector []float64, modelKey string) (ProjectSourceSearchResponse, error) {
	var response ProjectSourceSearchResponse
	body, err := json.Marshal(struct {
		Q        string    `json:"q"`
		Limit    int       `json:"limit"`
		Vector   []float64 `json:"vector"`
		ModelKey string    `json:"model_key"`
	}{Q: query, Limit: limit, Vector: vector, ModelKey: modelKey})
	if err != nil {
		return response, err
	}
	path := "/chat-projects/" + strconv.Itoa(projectID) + "/sources/search"
	err = c.projectSourceJSON(ctx, http.MethodPost, path, nil, bytes.NewReader(body), &response)
	if err == nil && (response.Results == nil || response.Mode != "keyword" && response.Mode != "hybrid") {
		err = ErrProjectSourcesUnavailable
	}
	return response, err
}
