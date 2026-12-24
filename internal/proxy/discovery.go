package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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

// RefreshModels asks all upstreams for their models. The answer of each one is used at once, so a slow upstream does
// not hold back the others.
func (s *Server) RefreshModels(ctx context.Context) error {
	return s.refreshUpstreams(ctx, s.upstreams)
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

	wasFailing := s.failing[target.id]
	s.failing[target.id] = err != nil
	if err != nil {
		err = fmt.Errorf("upstream %q: %w", target.id, sanitizeTransportError(err))
		if !wasFailing {
			s.logger.Warn("upstream does not list its models", "upstream", target.id, "error", err)
		}
		if target.upType == "llamacpp" {
			s.engine.ClearUpstreamRuntime(target.id)
		}
		s.engine.RecordUpstreamHealth(target.id, false, 0, errors.Unwrap(err).Error())

		return err
	}
	if wasFailing {
		s.logger.Info("upstream lists its models again", "upstream", target.id)
	}

	s.lastModels[target.id] = answer
	var all []policy.DiscoveredModel
	for _, t := range s.upstreams {
		all = append(all, s.lastModels[t.id].models...)
	}
	s.engine.UpdateDiscoveredModelsWithMeta(all)
	if target.upType == "llamacpp" {
		recordLlamaCPPRuntime(s.engine, target.id, answer.models)
	}
	s.engine.RecordUpstreamHealth(target.id, true, len(answer.models), "")

	return nil
}

func fetchUpstreamModels(ctx context.Context, target *upstreamTarget) (upstreamModels, error) {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.url.String()+"/v1/models", nil)
	if err != nil {
		return upstreamModels{}, err
	}
	if target.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+target.apiKey)
	}

	resp, err := target.httpClient.Do(req)
	if err != nil {
		return upstreamModels{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return upstreamModels{}, fmt.Errorf("upstream /v1/models returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, modelsMaxBodyBytes))
	if err != nil {
		return upstreamModels{}, err
	}
	models, err := parseDiscoveredModels(body, target.id)
	if err != nil {
		return upstreamModels{}, err
	}

	return upstreamModels{models: models, rawItems: parseRawModelItems(body, target.id)}, nil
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
// models of the missing ones are unknown.
func (s *Server) AllUpstreamsDiscovered() bool {
	s.modelsMu.RLock()
	defer s.modelsMu.RUnlock()

	return len(s.lastModels) == len(s.upstreams)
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
// their models again, so that a new model works at once.
func (s *Server) lookupModel(ctx context.Context, userID, name string) (string, error) {
	id, err := s.engine.LookupModel(userID, name)
	if err == nil || errors.Is(err, policy.ErrModelNotAllowed) {
		return id, err
	}
	s.askAgain(ctx)

	return s.engine.LookupModel(userID, name)
}

func (s *Server) askAgain(ctx context.Context) {
	s.askAgainMu.Lock() // requests which come in the meantime use the same answer
	defer s.askAgainMu.Unlock()

	if !s.askedAgainAt.IsZero() && time.Since(s.askedAgainAt) < askAgainInterval {
		return
	}

	// A request must not wait for an upstream which is off. The regular refresh finds out when it is back.
	s.modelsMu.RLock()
	targets := slices.DeleteFunc(slices.Clone(s.upstreams), func(t *upstreamTarget) bool { return s.failing[t.id] })
	s.modelsMu.RUnlock()

	_ = s.refreshUpstreams(context.WithoutCancel(ctx), targets) // the health of the upstreams has the errors
	s.askedAgainAt = time.Now()
}
