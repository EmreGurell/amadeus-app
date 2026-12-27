package ollama

import (
	"context"
	"net/http"
	"slices"
	"time"

	"amadeus/internal/boundedmap"
)

// What a model can do, as its server states it (/api/show capabilities). The
// server refuses a whole request (HTTP 400, "does not support tools", "does
// not support thinking") that carries tools or asks for thinking when the
// model has no such capability, so neither goes to one. A server that states
// nothing (an old one, or a failed read) is asked for both, as before.
const (
	capabilityTools    = "tools"
	capabilityThinking = "thinking"
	// capabilityTTL is how long a stated answer is reused.
	capabilityTTL = 10 * time.Minute
	// capabilityRetry is how long a failed read counts as "nothing stated":
	// one turn asks several times, and a hung server must not hold each.
	capabilityRetry = 30 * time.Second
)

type shownCapabilities struct {
	names   []string
	expires time.Time
}

var capabilityCache = boundedmap.New[lengthKey, shownCapabilities](lengthCacheSize)

// lacks reports whether the server states what model can do and name is not
// among it.
func lacks(ctx context.Context, client *http.Client, baseURL, model, name string) bool {
	baseURL = normalBaseURL(baseURL)
	names := []string(nil)
	if e, ok := capabilityCache.Get(lengthKey{baseURL, model}); ok && time.Now().Before(e.expires) {
		names = e.names
	} else {
		names = requestShow(ctx, client, baseURL, model).capabilities
	}
	return names != nil && !slices.Contains(names, name)
}

// RefusesTools implements harness.ToolRefuser.
func (p *Provider) RefusesTools(ctx context.Context, model string) bool {
	return lacks(ctx, p.client, p.baseURL, model, capabilityTools)
}

// fitCapabilities takes out of wire what its model would refuse.
func (p *Provider) fitCapabilities(ctx context.Context, wire *wireRequest) {
	if wire.Think != nil && *wire.Think && lacks(ctx, p.client, p.baseURL, wire.Model, capabilityThinking) {
		wire.Think = nil
	}
	if len(wire.Tools) > 0 && p.RefusesTools(ctx, wire.Model) {
		wire.Tools = nil
	}
}
