package agents

import "errors"

// SourceSummaryModel shares the existing user-profile state file.
type SourceSummaryModel struct {
	AccountID string `json:"account_id"`
	Model     string `json:"model"`
}

type userProfileState struct {
	UserProfile
	SourceSummaryModel   *SourceSummaryModel   `json:"source_summary_model,omitempty"`
	SourceEmbeddingModel *SourceEmbeddingModel `json:"source_embedding_model,omitempty"`
}

func (s *UserProfileStore) LoadSummaryModel() (*SourceSummaryModel, error) {
	if s == nil || s.path == "" {
		return nil, errors.New("user profile path is not configured")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.loadState()
	return state.SourceSummaryModel, err
}

func (s *UserProfileStore) SaveSummaryModel(model *SourceSummaryModel) error {
	if s == nil || s.path == "" {
		return errors.New("user profile path is not configured")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.loadState()
	if err != nil {
		return err
	}
	state.SourceSummaryModel = model
	return s.saveState(state)
}
