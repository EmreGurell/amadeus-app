package sourcesummary

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/router"
)

const (
	PollInterval = 30 * time.Second
	maxBackoff   = 5 * time.Minute
	batchLimit   = 5
	maxAttempts  = 3
)

type Backend interface {
	PendingSummaries(context.Context, int) ([]agents.PendingSourceSummary, error)
	SetSourceSummary(context.Context, int, int, agents.SourceSummaryUpdate) error
}

type ModelCaller interface {
	RouteToolless(context.Context, router.Request, string) (*router.Response, error)
}

type sourceKey struct{ projectID, sourceID int }

type sourceRevision struct {
	contentVersion int64
	updatedAt      string
}

type Service struct {
	backend       Backend
	selector      *Selector
	caller        ModelCaller
	logf          func(string, ...any)
	wait          func(context.Context, time.Duration) bool
	mu            sync.Mutex
	attempts      map[sourceKey]int
	updates       map[sourceKey]agents.SourceSummaryUpdate
	revisions     map[sourceKey]sourceRevision
	noModelLogged bool
}

func New(backend Backend, selector *Selector, caller ModelCaller) *Service {
	return &Service{backend: backend, selector: selector, caller: caller, logf: log.Printf,
		wait: wait, attempts: make(map[sourceKey]int), updates: make(map[sourceKey]agents.SourceSummaryUpdate), revisions: make(map[sourceKey]sourceRevision)}
}

func (s *Service) Run(ctx context.Context) {
	nextBackoff := PollInterval
	unavailableLogged := false
	for ctx.Err() == nil {
		delay := PollInterval
		if err := s.poll(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			if !unavailableLogged {
				s.logf("source summaries: backend or settings unavailable; backing off")
				unavailableLogged = true
			}
			delay = nextBackoff
			nextBackoff = min(nextBackoff*2, maxBackoff)
		} else {
			nextBackoff, unavailableLogged = PollInterval, false
		}
		if !s.wait(ctx, delay) {
			return
		}
	}
}

func (s *Service) poll(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	pending, err := s.backend.PendingSummaries(ctx, batchLimit)
	if err != nil || len(pending) == 0 {
		return err
	}
	pending, err = s.retryUpdates(ctx, pending)
	if err != nil || len(pending) == 0 {
		return err
	}
	selection, err := s.selector.Resolve(ctx)
	if err != nil {
		return err
	}
	if selection.Effective.Source == "unavailable" {
		return ErrCatalogUnavailable
	}
	if selection.Effective.Source == "none" {
		if !s.noModelLogged {
			s.logf("source summaries: no suitable tool-free model; waiting")
			s.noModelLogged = true
		}
		return nil
	}
	for _, source := range pending[:min(len(pending), batchLimit)] {
		if source.Kind == "vault" {
			continue
		}
		if err := s.process(ctx, source, selection.Effective); err != nil {
			if errors.Is(err, router.ErrNoAvailableAccount) || errors.Is(err, router.ErrInvalidAccount) || errors.Is(err, router.ErrToollessUnsupported) || errors.Is(err, router.ErrModelChatUnsupported) {
				return nil
			}
			return err
		}
	}
	return nil
}

func (s *Service) retryUpdates(ctx context.Context, pending []agents.PendingSourceSummary) ([]agents.PendingSourceSummary, error) {
	remaining := pending[:0]
	for _, source := range pending {
		key := sourceKey{projectID: source.ProjectID, sourceID: source.ID}
		if _, queued := s.updates[key]; queued {
			// A completed result only needs the backend, even if its model
			// account has since been removed or entered cooldown.
			if err := s.process(ctx, source, Target{}); err != nil {
				return nil, err
			}
		} else {
			remaining = append(remaining, source)
		}
	}
	return remaining, nil
}

func (s *Service) process(ctx context.Context, source agents.PendingSourceSummary, selected Target) error {
	key := sourceKey{projectID: source.ProjectID, sourceID: source.ID}
	if _, queued := s.updates[key]; !queued {
		s.rememberRevision(key, source)
		if err := s.summarize(ctx, source, selected, key); err != nil {
			return err
		}
	}
	update, queued := s.updates[key]
	if !queued {
		return nil
	}
	err := s.backend.SetSourceSummary(ctx, source.ProjectID, source.ID, update)
	if err == nil || errors.Is(err, agents.ErrProjectSourceNotFound) || errors.Is(err, agents.ErrSourceSummaryConflict) {
		delete(s.attempts, key)
		delete(s.updates, key)
		delete(s.revisions, key)
		return nil
	}
	return err
}

func (s *Service) rememberRevision(key sourceKey, source agents.PendingSourceSummary) {
	revision := sourceRevision{updatedAt: source.UpdatedAt}
	if source.ContentVersion != nil {
		revision = sourceRevision{contentVersion: *source.ContentVersion}
	}
	if previous, ok := s.revisions[key]; ok && previous != revision {
		delete(s.attempts, key)
	}
	s.revisions[key] = revision
}

func summaryUpdate(source agents.PendingSourceSummary) agents.SourceSummaryUpdate {
	if source.ContentVersion != nil {
		version := *source.ContentVersion
		return agents.SourceSummaryUpdate{IfContentVersion: &version}
	}
	return agents.SourceSummaryUpdate{IfUpdatedAt: source.UpdatedAt}
}

func (s *Service) summarize(ctx context.Context, source agents.PendingSourceSummary, selected Target, key sourceKey) error {
	start := time.Now()
	response, err := s.caller.RouteToolless(ctx, router.Request{Brand: selected.Brand, AccountID: selected.AccountID,
		Model: selected.Model, Prompt: Prompt(source)}, SystemInstruction)
	s.logf("source summary: account=%s model=%s duration=%s", selected.AccountID, selected.Model, time.Since(start))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, router.ErrModelChatUnsupported) {
		s.selector.ExcludeModel(selected)
		return err
	}
	if errors.Is(err, router.ErrNoAvailableAccount) || errors.Is(err, router.ErrInvalidAccount) || errors.Is(err, router.ErrToollessUnsupported) {
		return err
	}
	var summary string
	if err == nil && response != nil && response.ExitCode == 0 {
		summary, err = NormalizeOutput(response.Output)
	} else if err == nil {
		err = errors.New("source summary model call failed")
	}
	if err == nil {
		update := summaryUpdate(source)
		update.Summary = summary
		s.updates[key] = update
	} else {
		s.attempts[key]++
		if s.attempts[key] >= maxAttempts {
			update := summaryUpdate(source)
			update.Failed = true
			s.updates[key] = update
		}
	}
	return nil
}

func wait(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
