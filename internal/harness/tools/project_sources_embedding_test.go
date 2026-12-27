package tools

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"amadeus/internal/agents"
)

type semanticProjectClient struct {
	fakeProjectSourcesClient
	mode       string
	configured bool
}

func (c *semanticProjectClient) SearchWithMode(_ context.Context, projectID int, query string, limit int) (agents.ProjectSourceSearchResponse, bool, error) {
	c.projectID, c.query, c.searchLimit = projectID, query, limit
	return agents.ProjectSourceSearchResponse{Results: c.searchHits, Mode: c.mode}, c.configured, c.searchErr
}

func TestProjectSourcesSemanticResultFormatAndFallbackHint(t *testing.T) {
	for _, tc := range []struct {
		mode       string
		configured bool
		hint       bool
	}{
		{"hybrid", true, false}, {"keyword", true, true}, {"keyword", false, false},
	} {
		client := &semanticProjectClient{mode: tc.mode, configured: tc.configured}
		client.searchHits = []agents.ProjectSourceSearchHit{{SourceID: 2, Title: "Document", Seq: 1, Snippet: "Text"}}
		result := NewProjectSourcesSearch(client, 7).Execute(context.Background(), projectSourcesToolInput(t, map[string]any{"query": "meeting"}))
		if result.IsError || client.projectID != 7 || client.searchLimit != 5 {
			t.Fatal("semantic tool failed")
		}
		want := projectSourcesReferenceNotice + "\n\n[2] Document · parça #1\nText"
		if tc.hint {
			want += "\n" + semanticSearchFallbackHint
		}
		if result.Output != want {
			t.Fatalf("output changed: %s", result.Output)
		}
	}
}

func TestProjectSourcesSemanticHintForEmptyAndTruncatedResults(t *testing.T) {
	client := &semanticProjectClient{mode: "keyword", configured: true}
	result := NewProjectSourcesSearch(client, 7).Execute(context.Background(), projectSourcesToolInput(t, map[string]any{"query": "meeting"}))
	if result.IsError || !strings.HasSuffix(result.Output, semanticSearchFallbackHint) || strings.Count(result.Output, semanticSearchFallbackHint) != 1 {
		t.Fatal("empty results lost hint")
	}
	client.searchHits = []agents.ProjectSourceSearchHit{{SourceID: 1, Snippet: strings.Repeat("ü", projectSourcesOutputLimit)}}
	result = NewProjectSourcesSearch(client, 7).Execute(context.Background(), projectSourcesToolInput(t, map[string]any{"query": "meeting"}))
	if result.IsError || utf8.RuneCountInString(result.Output) > projectSourcesOutputLimit || !strings.HasSuffix(result.Output, semanticSearchFallbackHint) {
		t.Fatal("truncated results lost hint or bound")
	}
}
