package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

const (
	// providerRefreshInterval is longer than for other upstreams, because the model lists of providers are long and
	// change rarely.
	providerRefreshInterval = 15 * time.Minute

	anthropicVersion = "2023-06-01"
)

// upstreamTarget is the HTTP side of one upstream. A change of its settings creates a new one.
type upstreamTarget struct {
	id               string
	cfg              config.UpstreamConfig // with the default values
	apiBase          string                // has /models and /chat/completions below it
	root             string                // apiBase without /v1, for the telemetry of some upstream types
	httpClient       *http.Client
	refreshedAt      time.Time // the last successful model list
	stopPolling      context.CancelFunc
	ollamaMeta       map[string]ollamaCacheEntry
	ollamaShowCursor int
}

func newUpstreamTarget(nu config.NamedUpstream) (*upstreamTarget, error) {
	base, err := config.APIBase(nu.Config.URL)
	if err != nil {
		return nil, fmt.Errorf("upstream %q: %w", nu.ID, err)
	}

	var transport *http.Transport
	if def, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = def.Clone()
	} else {
		transport = &http.Transport{}
	}
	transport.ResponseHeaderTimeout = nu.Config.HeaderTimeout
	transport.MaxIdleConnsPerHost = 64

	return &upstreamTarget{
		id:      nu.ID,
		cfg:     nu.Config,
		apiBase: base.String(),
		root:    strings.TrimSuffix(base.String(), "/v1"),
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   0, // Never cap long streaming responses; per-chunk write deadlines apply.
			// A redirect can lead to another host, which must not get the request and the API key.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		stopPolling: func() {},
		ollamaMeta:  make(map[string]ollamaCacheEntry),
	}, nil
}

func (t *upstreamTarget) isProvider() bool { return config.IsProvider(t.cfg.Type) }

// hasAccount is also true for a provider which has no type of its own.
func (t *upstreamTarget) hasAccount() bool { return t.isProvider() || t.cfg.APIKey != "" }

// authorize adds the credentials of kapi to a request.
func (t *upstreamTarget) authorize(req *http.Request) {
	isAnthropic := t.cfg.Type == "anthropic"
	switch {
	case t.cfg.APIKey == "":
	case isAnthropic && !strings.HasSuffix(req.URL.Path, "/chat/completions"): // only this path has the format of OpenAI
		req.Header.Set("X-Api-Key", t.cfg.APIKey)
	default:
		req.Header.Set("Authorization", "Bearer "+t.cfg.APIKey)
	}
	if isAnthropic && req.Header.Get("Anthropic-Version") == "" {
		req.Header.Set("Anthropic-Version", anthropicVersion)
	}
}

// targets returns the current upstreams, sorted by ID. The slice is never changed.
func (s *Server) targets() []*upstreamTarget {
	s.modelsMu.RLock()
	defer s.modelsMu.RUnlock()

	return s.upstreams
}

func (s *Server) upstream(id string) *upstreamTarget {
	for _, t := range s.targets() {
		if t.id == id {
			return t
		}
	}

	return nil
}

// SetUpstreams replaces the upstreams. Those without a change keep their connections, and kapi asks the others for
// their models in the background. Running requests are not affected.
func (s *Server) SetUpstreams(upstreams []config.NamedUpstream) error {
	s.modelsMu.Lock()
	defer s.modelsMu.Unlock()

	current := make(map[string]*upstreamTarget, len(s.upstreams))
	for _, t := range s.upstreams {
		current[t.id] = t
	}

	next := make([]*upstreamTarget, 0, len(upstreams))
	var changed []*upstreamTarget
	for _, nu := range upstreams {
		old := current[nu.ID]
		if old != nil && reflect.DeepEqual(old.cfg, nu.Config) {
			next = append(next, old)
			delete(current, nu.ID)

			continue
		}
		t, err := newUpstreamTarget(nu)
		if err != nil {
			return err
		}
		next = append(next, t)
		changed = append(changed, t)
	}
	if len(changed) == 0 && len(current) == 0 {
		return nil
	}

	for id, old := range current { // changed or removed
		old.stopPolling()
		old.httpClient.CloseIdleConnections()
		delete(s.failing, id)
		i := slices.IndexFunc(next, func(t *upstreamTarget) bool { return t.id == id })
		if i < 0 || next[i].apiBase != old.apiBase || next[i].cfg.Type != old.cfg.Type {
			delete(s.lastModels, id)
		} else if answer, ok := s.lastModels[id]; ok {
			s.lastModels[id] = answer.offeredBy(next[i])
		}
	}
	s.upstreams = next // the engine has already forgotten the models which are gone

	if s.background != nil {
		for _, t := range changed {
			s.startPollingLocked(t)
		}
		go func() { _ = s.refreshUpstreams(s.background, changed) }()
	}

	return nil
}

// publishModelsLocked tells the policy engine which models the upstreams have.
func (s *Server) publishModelsLocked() {
	var all []policy.DiscoveredModel
	for _, t := range s.upstreams {
		all = append(all, s.lastModels[t.id].models...)
	}
	s.engine.UpdateDiscoveredModelsWithMeta(all)
}

// offeredBy returns the models which clients can use, with the names which they get from kapi.
func (m upstreamModels) offeredBy(t *upstreamTarget) upstreamModels {
	out := upstreamModels{rawItems: make(map[string]json.RawMessage, len(m.rawItems))}
	for _, dm := range m.models {
		id := dm.ID
		_, name := config.SplitModelID(id)
		if t.cfg.Type == "google" {
			name = strings.TrimPrefix(name, "models/")
			dm.ID = config.ModelID(t.id, name)
		}
		if t.cfg.Type == "openrouter" && strings.HasSuffix(name, ":batch") {
			continue // only for the batch API of OpenRouter
		}
		if !t.cfg.OffersModel(name) {
			continue
		}
		if t.cfg.Type == "anthropic" && dm.Capabilities.Tools == nil {
			dm.Capabilities.Tools = new(true) // all have it, but the list does not say it
		}
		if dm.Kind == "" && t.isProvider() {
			dm.Kind = kindFromName(name)
		}
		out.models = append(out.models, dm)
		out.rawItems[dm.ID] = m.rawItems[id]
	}

	return out
}

// kindFromName guesses the kind of a model at a provider, because most of them do not report it. Chat models have no
// common pattern, so the result is empty for them.
func kindFromName(name string) string {
	contains := func(parts ...string) bool {
		return slices.ContainsFunc(parts, func(part string) bool { return strings.Contains(name, part) })
	}
	switch {
	case contains("embedding"):
		return string(config.ModelKindEmbedding)
	case contains("whisper", "-tts", "tts-", "transcribe"):
		return string(config.ModelKindAudio)
	case contains("dall-e", "gpt-image", "imagen-"):
		return string(config.ModelKindImage)
	default:
		return ""
	}
}

var errNoAPIKey = errors.New("the API key is missing")

var errNoModelList = errors.New("the answer is not a list of models")

// upstreamStatusError is an answer of an upstream with an unexpected status.
type upstreamStatusError struct {
	path    string
	status  int
	problem *upstreamProblem // nil when it says nothing about the reason
}

func (e *upstreamStatusError) Error() string {
	if e.problem != nil {
		return e.problem.admin
	}

	return fmt.Sprintf("upstream %s returned HTTP %d", e.path, e.status)
}

// getJSON returns the body of a successful answer.
func (t *upstreamTarget) getJSON(ctx context.Context, address, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address+path, nil)
	if err != nil {
		return nil, err
	}
	t.authorize(req)

	resp, err := t.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, modelsMaxBodyBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &upstreamStatusError{
			path: path, status: resp.StatusCode, problem: problemOf(t, resp, body),
		}
	}

	return body, err
}

func fetchUpstreamModels(ctx context.Context, target *upstreamTarget) (upstreamModels, error) {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()

	if target.isProvider() && target.cfg.APIKey == "" {
		return upstreamModels{}, errNoAPIKey
	}
	path := "/models"
	switch target.cfg.Type {
	case "anthropic":
		path += "?limit=1000" // otherwise only the first 20
	case "openrouter":
		// Only the models which the API key can use, the other list is public and ignores the key. Without the
		// parameter, only models which answer with text are in the list. Its image models have an API which kapi lacks.
		path += "/user?output_modalities=text,embeddings,rerank,speech,transcription"
	}

	body, err := target.getJSON(ctx, target.apiBase, path)
	if err != nil {
		return upstreamModels{}, err
	}
	models, err := parseDiscoveredModels(body, target.id)
	if err != nil {
		return upstreamModels{}, errNoModelList
	}

	return upstreamModels{models: models, rawItems: parseRawModelItems(body, target.id)}, nil
}

// UpstreamCheck is the result of a connection test.
type UpstreamCheck struct {
	Type    string // the upstream type which kapi has recognized, empty when unknown
	Models  []string
	Problem string // why the upstream cannot be used, empty when it works
}

// CheckUpstream asks an upstream for its models without adding it.
func CheckUpstream(ctx context.Context, uc config.UpstreamConfig) UpstreamCheck {
	const id = "check"

	uc.Models = nil // the caller wants to see all
	resolved := config.Config{Upstreams: map[string]config.UpstreamConfig{id: uc}}.ResolvedUpstreams()
	target, err := newUpstreamTarget(resolved[0])
	if err != nil {
		return UpstreamCheck{Problem: err.Error()}
	}
	defer target.httpClient.CloseIdleConnections()

	answer, err := fetchUpstreamModels(ctx, target)
	if err != nil {
		return UpstreamCheck{Problem: explainCheckError(target, err)}
	}

	out := UpstreamCheck{Type: uc.Type}
	for _, m := range answer.offeredBy(target).models {
		_, name := config.SplitModelID(m.ID)
		out.Models = append(out.Models, name)
	}
	slices.Sort(out.Models)
	if !target.isProvider() {
		out.Type = detectUpstreamType(ctx, target, answer)
	}

	return out
}

func explainCheckError(target *upstreamTarget, err error) string {
	host, address := target.id, ""
	if u, parseErr := url.Parse(target.apiBase); parseErr == nil {
		u.User = nil // can contain a password
		host, address = u.Host, u.String()
	}

	var (
		status *upstreamStatusError
		dns    *net.DNSError
		netErr net.Error
	)
	switch {
	case errors.As(err, &status) && status.problem != nil:
		return status.problem.admin
	case errors.As(err, &status) && status.status == http.StatusNotFound:
		return fmt.Sprintf("%s answers, but has no list of models at %s/models. Check the path of the address.",
			host, address)
	case errors.As(err, &status):
		return fmt.Sprintf("%s answers with an error (HTTP %d).", host, status.status)
	case errors.Is(err, errNoAPIKey):
		return "The API key is missing."
	case errors.Is(err, errNoModelList):
		return "The answer is not a list of models. Check the address."
	case errors.As(err, &dns):
		return fmt.Sprintf("kapi cannot find the host %s.", dns.Name)
	case errors.As(err, &netErr) && netErr.Timeout():
		return host + " does not answer in time."
	case errors.As(err, &netErr):
		return fmt.Sprintf("kapi cannot connect to %s. Check that the server runs and that kapi can reach it.", host)
	default:
		return sanitizeTransportError(err).Error()
	}
}

// detectUpstreamType recognizes a server by its model list or by the addresses which only this type has.
func detectUpstreamType(ctx context.Context, target *upstreamTarget, answer upstreamModels) string {
	for _, raw := range answer.rawItems {
		var item struct {
			OwnedBy string `json:"owned_by"`
		}
		_ = json.Unmarshal(raw, &item)
		switch item.OwnedBy {
		case "vllm", "llamacpp", "sglang":
			return item.OwnedBy
		}
	}

	types := []string{"omlx", "ollama", "lmstudio"}
	found := make([]bool, len(types))
	var wg sync.WaitGroup
	for i, serverType := range types {
		probe := *target
		probe.cfg.Type = serverType
		wg.Go(func() {
			rt, err := pollUpstreamRuntime(ctx, &probe)
			found[i] = err == nil && (len(rt.Models) > 0 || rt.MemoryLimitBytes != nil || rt.DefaultUnloaded)
		})
	}
	wg.Wait()
	if i := slices.Index(found, true); i >= 0 {
		return types[i]
	}

	return "generic"
}
