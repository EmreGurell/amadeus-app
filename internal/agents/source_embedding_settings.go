package agents

import "errors"

type SourceEmbeddingModel struct {
	AccountID string `json:"account_id"`
	Model     string `json:"model"`
}

func (s *UserProfileStore) LoadEmbeddingModel() (*SourceEmbeddingModel, error) {
	if s == nil || s.path == "" {
		return nil, errors.New("user profile path is not configured")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.loadState()
	return state.SourceEmbeddingModel, err
}

func (s *UserProfileStore) SaveEmbeddingModel(model *SourceEmbeddingModel) error {
	if s == nil || s.path == "" {
		return errors.New("user profile path is not configured")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.loadState()
	if err != nil {
		return err
	}
	state.SourceEmbeddingModel = model
	return s.saveState(state)
}
