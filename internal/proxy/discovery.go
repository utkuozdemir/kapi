package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

const (
	discoveryTimeout = 10 * time.Second

	// askAgainInterval limits how often a request for an unknown model makes kapi ask the upstreams for their models.
	askAgainInterval = 10 * time.Second
)

// upstreamModels is the last answer of an upstream to GET /v1/models.
type upstreamModels struct {
	models   []policy.DiscoveredModel
	rawItems map[string]json.RawMessage // by the full name
}

// RefreshModels asks the upstreams for their models, providers only every providerRefreshInterval. The answer of each one
// is used at once, so a slow upstream does not hold back the others.
func (s *Server) RefreshModels(ctx context.Context) error {
	return s.refreshUpstreams(ctx, s.targetsToAsk(func(t *upstreamTarget) bool {
		return !t.isProvider() || s.failing[t.id] || time.Since(t.refreshedAt) >= providerRefreshInterval
	}))
}

func (s *Server) targetsToAsk(ask func(t *upstreamTarget) bool) []*upstreamTarget {
	s.modelsMu.RLock()
	defer s.modelsMu.RUnlock()

	return slices.DeleteFunc(slices.Clone(s.upstreams), func(t *upstreamTarget) bool { return !ask(t) })
}

func (s *Server) refreshUpstreams(ctx context.Context, targets []*upstreamTarget) error {
	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Go(func() { errs[i] = s.refreshUpstream(ctx, target) })
	}
	wg.Wait()

	return errors.Join(errs...)
}

func (s *Server) refreshUpstream(ctx context.Context, target *upstreamTarget) error {
	answer, err := fetchUpstreamModels(ctx, target)
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err() // says nothing about the upstream
	}

	s.modelsMu.Lock()
	defer s.modelsMu.Unlock()

	if !slices.Contains(s.upstreams, target) {
		return nil // removed or changed in the meantime
	}

	wasFailing := s.failing[target.id]
	s.failing[target.id] = err != nil
	if err != nil {
		err = fmt.Errorf("upstream %q: %w", target.id, sanitizeTransportError(err))
		if !wasFailing {
			s.logger.Warn("upstream does not list its models", "upstream", target.id, "error", err)
		}
		if target.cfg.Type == "llamacpp" {
			s.engine.ClearUpstreamRuntime(target.id)
		}
		s.engine.RecordUpstreamHealth(target.id, false, 0, explainCheckError(target, errors.Unwrap(err)))

		return err
	}
	if wasFailing {
		s.logger.Info("upstream lists its models again", "upstream", target.id)
	}

	answer = answer.offeredBy(target)
	target.refreshedAt = time.Now()
	s.lastModels[target.id] = answer
	s.publishModelsLocked()
	if target.cfg.Type == "llamacpp" {
		recordLlamaCPPRuntime(s.engine, target.id, answer.models)
	}
	s.engine.RecordUpstreamHealth(target.id, true, len(answer.models), "")

	return nil
}

// parseRawModelItems returns the items of a model list by the full name of the model.
func parseRawModelItems(body []byte, upstreamID string) map[string]json.RawMessage {
	var list struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil
	}

	out := make(map[string]json.RawMessage, len(list.Data))
	for _, item := range list.Data {
		var meta struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(item, &meta); err != nil || meta.ID == "" {
			continue
		}
		if id := config.ModelID(upstreamID, meta.ID); out[id] == nil {
			out[id] = item
		}
	}

	return out
}

// AllUpstreamsDiscovered reports whether every upstream has answered at least once since the start. Until then, the
// models of the missing ones are unknown. A provider which does not answer is left out, because its API key is
// usually missing or wrong, and asking more often does not change that.
func (s *Server) AllUpstreamsDiscovered() bool {
	s.modelsMu.RLock()
	defer s.modelsMu.RUnlock()

	for _, t := range s.upstreams {
		if _, ok := s.lastModels[t.id]; !ok && (!t.isProvider() || !s.failing[t.id]) {
			return false
		}
	}

	return true
}

// discoveredModelNames returns the names which the models have on the upstream.
func (s *Server) discoveredModelNames(upstreamID string) []string {
	s.modelsMu.RLock()
	defer s.modelsMu.RUnlock()

	models := s.lastModels[upstreamID].models
	names := make([]string, 0, len(models))
	for _, m := range models {
		_, name := config.SplitModelID(m.ID)
		names = append(names, name)
	}
	slices.Sort(names)

	return names
}

// lookupModel returns the full name of the model which a user means. When it is unknown, kapi asks the upstreams for
// their models again, so that a new model works at once. It does the same for a model which the user may not use,
// because a faster answer would show that the model exists.
func (s *Server) lookupModel(ctx context.Context, userID, name string) (string, error) {
	id, err := s.engine.LookupModel(userID, name)
	if err == nil {
		return id, nil
	}
	s.askAgain(ctx)

	return s.engine.LookupModel(userID, name)
}

func (s *Server) askAgain(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}

	s.askAgainMu.Lock()
	if s.askAgainDone != nil {
		done := s.askAgainDone
		s.askAgainMu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}

		return
	}

	if !s.askedAgainAt.IsZero() && time.Since(s.askedAgainAt) < askAgainInterval {
		s.askAgainMu.Unlock()

		return
	}

	done := make(chan struct{})
	s.askAgainDone = done
	s.askAgainMu.Unlock()

	go func() {
		defer func() {
			s.askAgainMu.Lock()
			s.askedAgainAt = time.Now()
			s.askAgainDone = nil
			close(done)
			s.askAgainMu.Unlock()
		}()

		// A request must not wait for an upstream which is off. The regular refresh finds out when it is back.
		targets := s.targetsToAsk(func(t *upstreamTarget) bool {
			return !s.failing[t.id] && (!t.isProvider() || time.Since(t.refreshedAt) >= time.Minute)
		})

		_ = s.refreshUpstreams(context.WithoutCancel(ctx), targets) // the health of the upstreams has the errors
	}()

	select {
	case <-done:
	case <-ctx.Done():
	}
}
