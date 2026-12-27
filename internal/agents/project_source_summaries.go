package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
)

type PendingSourceSummary struct {
	ID             int    `json:"id"`
	ProjectID      int    `json:"project_id"`
	Title          string `json:"title"`
	Kind           string `json:"kind"`
	ContentHead    string `json:"content_head"`
	UpdatedAt      string `json:"updated_at,omitempty"`
	ContentVersion *int64 `json:"content_version,omitempty"`
}

var ErrSourceSummaryConflict = errors.New("Kaynak özet yazılırken değişti")

type SourceSummaryUpdate struct {
	Summary          string `json:"summary,omitempty"`
	Failed           bool   `json:"failed,omitempty"`
	IfUpdatedAt      string `json:"if_updated_at,omitempty"`
	IfContentVersion *int64 `json:"if_content_version,omitempty"`
}

func (c *ProjectInstructionsClient) PendingSummaries(ctx context.Context, limit int) ([]PendingSourceSummary, error) {
	var pending []PendingSourceSummary
	params := url.Values{"limit": []string{strconv.Itoa(limit)}}
	if err := c.getProjectSourceJSON(ctx, "/project-source-summaries/pending", params, &pending); err != nil {
		return nil, err
	}
	if pending == nil {
		return nil, ErrProjectSourcesUnavailable
	}
	return pending, nil
}

func (c *ProjectInstructionsClient) SetSourceSummary(ctx context.Context, projectID, sourceID int, update SourceSummaryUpdate) error {
	body, err := json.Marshal(update)
	if err != nil {
		return err
	}
	path := "/chat-projects/" + strconv.Itoa(projectID) + "/sources/" + strconv.Itoa(sourceID) + "/summary"
	err = c.projectSourceJSON(ctx, http.MethodPut, path, nil, bytes.NewReader(body), nil)
	if errors.Is(err, ErrProjectSourceVault) {
		return ErrSourceSummaryConflict
	}
	return err
}
