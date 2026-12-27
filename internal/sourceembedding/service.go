package sourceembedding

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"amadeus/internal/agents"
)

const (
	PollInterval = 10 * time.Second
	batchLimit   = 16
	maxBackoff   = 5 * time.Minute
)

type Backend interface {
	PendingEmbeddings(context.Context, string, int) ([]agents.PendingSourceEmbedding, error)
	SetEmbeddings(context.Context, string, []agents.SourceEmbeddingItem) error
	EmbeddingStats(context.Context, string) (*agents.SourceEmbeddingProgress, error)
	DeleteEmbeddings(context.Context, string) error
}

type Service struct {
	backend     Backend
	selector    *Selector
	caller      Embedder
	logf        func(string, ...any)
	waitNext    func(context.Context, time.Duration) bool
	roundMu     sync.Mutex
	configureMu sync.Mutex
	mu          sync.Mutex
	cancel      context.CancelFunc
	configuring bool
	blocked     string
	lastError   string
	changes     chan struct{}
}

func New(backend Backend, selector *Selector, caller Embedder) *Service {
	s := &Service{backend: backend, selector: selector, caller: caller, logf: log.Printf, changes: make(chan struct{}, 1)}
	s.waitNext = s.wait
	return s
}

func (s *Service) Selector() *Selector { return s.selector }

func (s *Service) Selection(ctx context.Context) (Selection, error) {
	selection, err := s.selector.Resolve()
	if err != nil {
		return selection, err
	}
	s.mu.Lock()
	selection.LastError = s.lastError
	s.mu.Unlock()
	if selection.Effective.Source == "configured" && s.backend != nil {
		progress, err := s.backend.EmbeddingStats(ctx, selection.Effective.ModelKey)
		if err == nil {
			selection.Progress = progress
		} else if selection.LastError == "" {
			selection.LastError = ErrBackendUnavailable.Error()
		}
	}
	return selection, nil
}

func (s *Service) Configure(ctx context.Context, setting agents.SourceEmbeddingModel) error {
	s.configureMu.Lock()
	defer s.configureMu.Unlock()
	setting.AccountID, setting.Model = strings.TrimSpace(setting.AccountID), strings.TrimSpace(setting.Model)
	if s.selector.Store == nil {
		return ErrSettingsUnavailable
	}
	if setting.AccountID != "" || setting.Model != "" {
		if err := s.selector.Validate(ctx, setting); err != nil {
			return err
		}
	}
	previous, err := s.selector.Resolve()
	if err != nil {
		return err
	}
	if previous.Configured != nil && *previous.Configured == setting {
		return nil
	}
	return s.replaceSetting(ctx, setting)
}

func (s *Service) replaceSetting(ctx context.Context, setting agents.SourceEmbeddingModel) error {
	s.pauseRound()
	s.roundMu.Lock()
	defer s.roundMu.Unlock()
	defer s.resumeRounds()
	modelKey := ""
	var saved *agents.SourceEmbeddingModel
	if setting.Model != "" {
		saved, modelKey = &setting, embeddingModelKey(setting)
	}
	if s.backend == nil || s.backend.DeleteEmbeddings(ctx, modelKey) != nil {
		return ErrBackendUnavailable
	}
	if s.selector.Store.SaveEmbeddingModel(saved) != nil {
		return ErrSettingsUnavailable
	}
	s.mu.Lock()
	s.blocked, s.lastError = "", ""
	s.mu.Unlock()
	return nil
}

func (s *Service) pauseRound() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.configuring = true
	if s.cancel != nil {
		s.cancel()
	}
}

func (s *Service) resumeRounds() {
	s.mu.Lock()
	s.configuring = false
	s.mu.Unlock()
	select {
	case s.changes <- struct{}{}:
	default:
	}
}

func (s *Service) Run(ctx context.Context) {
	backoff, warned := PollInterval, false
	for ctx.Err() == nil {
		more, err := s.poll(ctx)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, context.Canceled) {
			backoff, warned = PollInterval, false
			continue
		}
		delay := PollInterval
		if err != nil {
			if !warned {
				s.logf("source embeddings: backend or Ollama unavailable; backing off")
				warned = true
			}
			delay, backoff = backoff, min(backoff*2, maxBackoff)
		} else {
			backoff, warned = PollInterval, false
			if more {
				continue
			}
		}
		if !s.waitNext(ctx, delay) {
			return
		}
	}
}

func (s *Service) wait(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-s.changes:
		return true
	case <-timer.C:
		return true
	}
}

func (s *Service) poll(parent context.Context) (bool, error) {
	s.roundMu.Lock()
	defer s.roundMu.Unlock()
	selection, err := s.selector.Resolve()
	if err != nil || selection.Effective.Source != "configured" {
		return false, err
	}
	ctx, finish, runnable := s.beginRound(parent, selection.Effective)
	if !runnable {
		return false, nil
	}
	defer finish()
	more, err := s.process(ctx, selection.Effective)
	if errors.Is(ctx.Err(), context.Canceled) {
		return false, ctx.Err()
	}
	if ctx.Err() != nil {
		more, err = false, ctx.Err()
	}
	return s.recordRound(selection.Effective, more, err)
}

func (s *Service) beginRound(parent context.Context, selected Target) (context.Context, func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.configuring || s.blocked == targetKey(selected) {
		return nil, nil, false
	}
	ctx, cancel := context.WithTimeout(parent, embedTimeout)
	s.cancel = cancel
	return ctx, func() {
		cancel()
		s.mu.Lock()
		s.cancel = nil
		s.mu.Unlock()
	}, true
}

func (s *Service) recordRound(selected Target, more bool, err error) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if errors.Is(err, ErrEmbeddingUnsupported) {
		s.blocked, s.lastError = targetKey(selected), ErrEmbeddingUnsupported.Error()
		return false, nil
	}
	if err != nil {
		s.lastError = safeError(err)
	} else {
		s.lastError = ""
	}
	return more, err
}

func (s *Service) process(ctx context.Context, selected Target) (bool, error) {
	if s.backend == nil {
		return false, ErrBackendUnavailable
	}
	pending, err := s.backend.PendingEmbeddings(ctx, selected.ModelKey, batchLimit)
	if err != nil || len(pending) == 0 {
		return false, err
	}
	pending = pending[:min(len(pending), batchLimit)]
	account, err := s.selector.Account(selected.AccountID)
	if err != nil {
		return false, err
	}
	texts := make([]string, len(pending))
	for i, chunk := range pending {
		texts[i] = chunk.Text
	}
	vectors, err := s.caller.Embed(ctx, account, selected.Model, texts)
	if err != nil {
		return false, err
	}
	if err = validateEmbeddings(vectors, len(pending)); err != nil {
		return false, err
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	items := make([]agents.SourceEmbeddingItem, len(pending))
	for i, chunk := range pending {
		items[i] = agents.SourceEmbeddingItem{ChunkID: chunk.ChunkID, Vector: vectors[i]}
	}
	err = s.backend.SetEmbeddings(ctx, selected.ModelKey, items)
	return len(pending) == batchLimit && err == nil, err
}

func (s *Service) EmbeddingConfigured() bool {
	selection, err := s.selector.Resolve()
	return err == nil && selection.Effective.Source == "configured"
}

func (s *Service) EmbedQuery(ctx context.Context, query string) ([]float64, string, error) {
	selection, err := s.selector.Resolve()
	if err != nil || selection.Effective.Source != "configured" {
		return nil, "", ErrEmbeddingUnavailable
	}
	s.mu.Lock()
	blocked := s.blocked == targetKey(selection.Effective)
	s.mu.Unlock()
	if blocked {
		return nil, "", ErrEmbeddingUnsupported
	}
	account, err := s.selector.Account(selection.Effective.AccountID)
	if err != nil {
		return nil, "", err
	}
	vectors, err := s.caller.Embed(ctx, account, selection.Effective.Model, []string{query})
	if err != nil {
		return nil, "", err
	}
	if err := validateEmbeddings(vectors, 1); err != nil {
		return nil, "", err
	}
	return vectors[0], selection.Effective.ModelKey, nil
}

func targetKey(target Target) string { return target.AccountID + "\x00" + target.ModelKey }

func safeError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrEmbeddingTimeout.Error()
	}
	if errors.Is(err, ErrInvalidEmbeddings) {
		return ErrInvalidEmbeddings.Error()
	}
	return ErrEmbeddingUnavailable.Error()
}
