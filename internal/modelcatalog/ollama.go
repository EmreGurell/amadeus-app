package modelcatalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"amadeus/internal/accounts"
)

const (
	OllamaBaseURL                 = "http://localhost:11434"
	ollamaCatalogTimeout          = 3 * time.Second
	ollamaCatalogBudget           = 4 * time.Second
	ollamaCapabilitiesParallelism = 4
	ollamaEstimatedCacheTTL       = 30 * time.Second
)

func (c *Catalog) listOllama(ctx context.Context, account accounts.Account) ([]Model, error) {
	ctx, cancel := context.WithTimeout(ctx, ollamaCatalogBudget)
	defer cancel()
	baseURL := strings.TrimRight(account.BaseURL, "/")
	if baseURL == "" {
		baseURL = OllamaBaseURL
	}
	// A custom transport may ignore cancellation; never wait for it past
	// the catalog deadline, even while reading the inventory response body.
	inventory := make(chan ollamaInventoryResult, 1)
	go func() {
		models, err := c.fetchOllamaInventory(ctx, baseURL)
		inventory <- ollamaInventoryResult{models: models, err: err}
	}()
	select {
	case <-ctx.Done():
		return nil, errors.New("ollama model catalog unavailable")
	case result := <-inventory:
		if result.err != nil {
			return nil, result.err
		}
		c.loadOllamaCapabilities(ctx, baseURL, result.models)
		return result.models, nil
	}
}

type ollamaInventoryResult struct {
	models []Model
	err    error
}

func (c *Catalog) fetchOllamaInventory(ctx context.Context, baseURL string) ([]Model, error) {
	ctx, cancel := context.WithTimeout(ctx, ollamaCatalogTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/tags", nil)
	if err != nil {
		return nil, errors.New("ollama model catalog request failed")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, errors.New("ollama model catalog unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("ollama model catalog unavailable")
	}
	var body struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&body); err != nil || body.Models == nil {
		return nil, errors.New("ollama model catalog response invalid")
	}
	models := make([]Model, 0, len(body.Models))
	for _, model := range body.Models {
		if model.Name != "" {
			models = append(models, Model{ID: model.Name, Label: model.Name})
		}
	}
	return models, nil
}

type ollamaModelKey struct{ baseURL, model string }

type ollamaCapabilitiesEntry struct {
	capabilities []string
	expiresAt    time.Time
}

func (c *Catalog) cachedOllamaCapabilities(baseURL, model string) ([]string, bool) {
	key := ollamaModelKey{baseURL: baseURL, model: model}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.ollamaCapabilitiesCache[key]
	if ok && c.now().Before(entry.expiresAt) {
		return cloneCapabilities(entry.capabilities), true
	}
	delete(c.ollamaCapabilitiesCache, key)
	return nil, false
}

func (c *Catalog) storeOllamaCapabilities(baseURL, model string, capabilities []string) {
	key := ollamaModelKey{baseURL: baseURL, model: model}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if entry, ok := c.ollamaCapabilitiesCache[key]; ok && capabilities == nil && entry.capabilities != nil && now.Before(entry.expiresAt) {
		return
	}
	ttl := CacheTTL
	if capabilities == nil {
		// Missing capabilities are an estimate; confirmed empty lists are not.
		ttl = ollamaEstimatedCacheTTL
	}
	c.ollamaCapabilitiesCache[key] = ollamaCapabilitiesEntry{
		capabilities: cloneCapabilities(capabilities), expiresAt: now.Add(ttl),
	}
}

type ollamaCapabilitiesJob struct {
	index int
	model string
}

type ollamaCapabilitiesResult struct {
	ollamaCapabilitiesJob
	capabilities []string
}

func (c *Catalog) uncachedOllamaModels(baseURL string, models []Model) []ollamaCapabilitiesJob {
	var pending []ollamaCapabilitiesJob
	for i := range models {
		if capabilities, ok := c.cachedOllamaCapabilities(baseURL, models[i].ID); ok {
			models[i].Capabilities = capabilities
			setOllamaImageInput(&models[i])
		} else {
			pending = append(pending, ollamaCapabilitiesJob{index: i, model: models[i].ID})
		}
	}
	return pending
}

func (c *Catalog) loadOllamaCapabilities(ctx context.Context, baseURL string, models []Model) {
	pending := c.uncachedOllamaModels(baseURL, models)
	jobs := make(chan ollamaCapabilitiesJob, len(pending))
	results := make(chan ollamaCapabilitiesResult, len(pending))
	for _, job := range pending {
		jobs <- job
	}
	close(jobs)
	for range min(ollamaCapabilitiesParallelism, len(pending)) {
		go c.ollamaCapabilitiesWorker(ctx, baseURL, jobs, results)
	}
	answered := make([]bool, len(models))
	for remaining := len(pending); remaining > 0; remaining-- {
		select {
		case result := <-results:
			models[result.index].Capabilities = result.capabilities
			setOllamaImageInput(&models[result.index])
			answered[result.index] = true
			c.storeOllamaCapabilities(baseURL, result.model, result.capabilities)
		case <-ctx.Done():
			for _, job := range pending {
				if !answered[job.index] {
					c.storeOllamaCapabilities(baseURL, job.model, nil)
				}
			}
			return
		}
	}
}

func (c *Catalog) ollamaCapabilitiesWorker(ctx context.Context, baseURL string, jobs <-chan ollamaCapabilitiesJob, results chan<- ollamaCapabilitiesResult) {
	for job := range jobs {
		if ctx.Err() != nil {
			return
		}
		capabilities := c.fetchOllamaCapabilities(ctx, baseURL, job.model)
		// Only the collector updates models and the cache. Late responses
		// cannot replace the fallback cached when the catalog deadline expired.
		results <- ollamaCapabilitiesResult{ollamaCapabilitiesJob: job, capabilities: capabilities}
	}
}

func (c *Catalog) fetchOllamaCapabilities(ctx context.Context, baseURL, model string) []string {
	select {
	case c.ollamaShowSlots <- struct{}{}:
		defer func() { <-c.ollamaShowSlots }()
	case <-ctx.Done():
		return nil
	}
	if ctx.Err() != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, ollamaCatalogTimeout)
	defer cancel()
	return c.requestOllamaCapabilities(ctx, baseURL, model)
}

func (c *Catalog) requestOllamaCapabilities(ctx context.Context, baseURL, model string) []string {
	body, err := json.Marshal(struct {
		Model string `json:"model"`
	}{Model: model})
	if err != nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/show", bytes.NewReader(body))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var reply struct {
		Capabilities []string `json:"capabilities"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&reply) != nil {
		return nil
	}
	return reply.Capabilities
}

func cloneCapabilities(capabilities []string) []string {
	if capabilities == nil {
		return nil
	}
	return append([]string{}, capabilities...)
}

// setOllamaImageInput derives ImageInput from a confirmed capability list;
// unknown capabilities leave it unknown.
func setOllamaImageInput(m *Model) {
	if m.Capabilities == nil {
		m.ImageInput = nil
		return
	}
	v := hasVision(m.Capabilities)
	m.ImageInput = &v
}
