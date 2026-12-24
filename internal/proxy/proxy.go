package proxy

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/usage"
)

const (
	retryBackoff           = 250 * time.Millisecond
	streamBufSize          = 32 << 10 // 32 KiB
	modelsMaxBodyBytes     = 4 << 20  // 4 MiB
	defaultBodyReadTimeout = 30 * time.Second
)

type clientEntry struct {
	id              string
	metricsClientID string
	userID          string
	userName        string
	role            config.Role
	key             []byte
	modelKinds      []string
}

func (c clientEntry) metricsClient() string {
	if c.metricsClientID != "" {
		return c.metricsClientID
	}

	return c.id
}

type ollamaCacheEntry struct {
	meta      policy.ModelRuntime
	expiresAt time.Time
}

type upstreamTarget struct {
	id                 string
	name               string
	upType             string
	groupID            string
	url                *url.URL
	rawURL             string
	apiKey             string
	defaultModelKind   string
	injectStreamUsage  bool
	retryOnStatus      []int
	streamWriteTimeout time.Duration
	httpClient         *http.Client
	ollamaMeta         map[string]ollamaCacheEntry
	ollamaShowCursor   int
}

// TrustedIdentity identifies the caller resolved from --trusted-header on --trusted-proxy-listen.
type TrustedIdentity struct {
	UserID   string
	UserName string
	ClientID string
	Role     config.Role
}

// Server is the OpenAI-compatible inference reverse proxy served on --proxy-listen
// and optionally on --trusted-proxy-listen.
type Server struct {
	cfg               config.Config
	upstreams         []*upstreamTarget
	routeMu           sync.RWMutex
	modelRoutes       map[string][]*upstreamTarget
	upstreamHealthy   map[string]bool
	lastModels        map[string][]policy.DiscoveredModel
	cachedModels      []policy.DiscoveredModel
	cachedRawItems    map[string]map[string]json.RawMessage
	hasHealthyModels  bool
	engine            *policy.Engine
	metrics           *metrics.Collector
	activity          *activity.Store
	logger            *slog.Logger
	clients           []clientEntry
	trustedHeader     string
	trustedNameHeader string
	identities        map[string]clientEntry
	portal            func(http.ResponseWriter, *http.Request, TrustedIdentity)
	bodyReadTimeout   time.Duration
}

// SetPortalHandler mounts the member self-service portal on --trusted-proxy-listen
// for non-inference paths. Every request is authenticated via --trusted-header before invoking h.
func (s *Server) SetPortalHandler(h func(http.ResponseWriter, *http.Request, TrustedIdentity)) {
	s.portal = h
}

// SetBodyReadTimeout configures the deadline for reading an inference request body.
func (s *Server) SetBodyReadTimeout(d time.Duration) {
	s.bodyReadTimeout = d
}

// New creates a proxy Server.
func New(
	cfg config.Config,
	engine *policy.Engine,
	col *metrics.Collector,
	store *activity.Store,
	logger *slog.Logger,
) (*Server, error) {
	resolved := cfg.ResolvedUpstreams()
	if len(resolved) == 0 {
		return nil, errors.New("at least one upstream is required")
	}

	targets := make([]*upstreamTarget, 0, len(resolved))

	for _, nu := range resolved {
		u, err := url.Parse(strings.TrimRight(nu.Config.URL, "/"))
		if err != nil {
			return nil, fmt.Errorf("parse upstream %q url: %w", nu.ID, err)
		}

		var transport *http.Transport
		if base, ok := http.DefaultTransport.(*http.Transport); ok {
			transport = base.Clone()
		} else {
			transport = &http.Transport{}
		}
		transport.ResponseHeaderTimeout = nu.Config.HeaderTimeout

		targets = append(targets, &upstreamTarget{
			id:                 nu.ID,
			name:               nu.Config.Name,
			upType:             nu.Config.Type,
			groupID:            nu.Config.Group,
			url:                u,
			rawURL:             nu.Config.URL,
			apiKey:             nu.Config.APIKey,
			defaultModelKind:   nu.Config.DefaultModelKind,
			injectStreamUsage:  nu.Config.InjectStreamUsage,
			retryOnStatus:      slices.Clone(nu.Config.RetryOnStatus),
			streamWriteTimeout: nu.Config.StreamWriteTimeout,
			httpClient: &http.Client{
				Transport: transport,
				Timeout:   0, // Never cap long streaming responses; per-chunk write deadlines apply.
			},
		})
		if nu.Config.Type == "ollama" {
			targets[len(targets)-1].ollamaMeta = make(map[string]ollamaCacheEntry)
		}
	}

	if logger == nil {
		logger = slog.Default()
	}

	entries := make([]clientEntry, 0, len(cfg.Clients))
	identities := make(map[string]clientEntry, len(cfg.Clients))
	for cid, cl := range cfg.Clients {
		usr := cfg.Users[cl.User]
		normIdent := strings.ToLower(strings.TrimSpace(cl.Identity))
		entry := clientEntry{
			id:         cid,
			userID:     cl.User,
			userName:   usr.Name,
			role:       usr.Role,
			key:        []byte(strings.TrimSpace(cl.Key)),
			modelKinds: slices.Clone(cl.ModelKinds),
		}
		entries = append(entries, entry)
		if normIdent != "" {
			identities[normIdent] = entry
		}
	}

	var trustedHeader string
	if h := strings.TrimSpace(cfg.TrustedHeader); h != "" {
		trustedHeader = http.CanonicalHeaderKey(h)
	}
	var trustedNameHeader string
	if h := strings.TrimSpace(cfg.TrustedNameHeader); h != "" {
		trustedNameHeader = http.CanonicalHeaderKey(h)
	}

	return &Server{
		cfg:               cfg,
		upstreams:         targets,
		modelRoutes:       make(map[string][]*upstreamTarget),
		upstreamHealthy:   make(map[string]bool, len(targets)),
		lastModels:        make(map[string][]policy.DiscoveredModel),
		engine:            engine,
		metrics:           col,
		activity:          store,
		logger:            logger,
		clients:           entries,
		trustedHeader:     trustedHeader,
		trustedNameHeader: trustedNameHeader,
		identities:        identities,
		bodyReadTimeout:   defaultBodyReadTimeout,
	}, nil
}

type statusTrackWriter struct {
	http.ResponseWriter

	wroteHeader bool
}

func (w *statusTrackWriter) WriteHeader(code int) {
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusTrackWriter) Write(p []byte) (int, error) {
	w.wroteHeader = true

	return w.ResponseWriter.Write(p)
}

func (w *statusTrackWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// Handler returns the HTTP handler for --proxy-listen with panic recovery.
func (s *Server) Handler() http.Handler {
	return s.wrapPanicRecovery(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.serveHTTP(w, r, activity.ListenerProxy, s.authenticateKeyRequest)
	}))
}

// TrustedHeaderHandler returns the HTTP handler for --trusted-proxy-listen.
// It authenticates strictly via the configured trusted identity header (ignoring
// API keys), blocks cross-origin browser requests, and recovers panics.
func (s *Server) TrustedHeaderHandler() http.Handler {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if s.portal == nil || p == "/healthz" || strings.HasPrefix(p, "/v1/") ||
			strings.HasPrefix(p, "/openai/") || p == "/openai" {
			s.serveHTTP(w, r, activity.ListenerTrustedProxy, s.authenticateHeaderRequest)

			return
		}

		allowProvision := isPortalRouteForProvision(r.Method, p)
		cl, status, code, reason, received, ok := s.authenticateHeader(r, allowProvision)
		if !ok {
			s.writePortalAuthError(w, r, status, code, reason, received)

			return
		}

		s.portal(w, r, TrustedIdentity{
			UserID:   cl.userID,
			UserName: cl.userName,
			ClientID: cl.id,
			Role:     cl.role,
		})
	})

	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1" || strings.HasPrefix(r.URL.Path, "/api/v1/") {
			writeError(w, r, http.StatusForbidden, "forbidden", "cross-origin request rejected", false)

			return
		}

		writeError(w, r, http.StatusForbidden, "forbidden", "cross-origin browser requests are not allowed", false)
	}))

	return s.wrapPanicRecovery(cop.Handler(inner))
}

func (s *Server) wrapPanicRecovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tw := &statusTrackWriter{ResponseWriter: w}
		defer func() {
			if rec := recover(); rec != nil {
				if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(rec)
				}

				s.logger.Error("panic recovered in proxy handler",
					"method", r.Method,
					"path", r.URL.Path,
					"panic", rec,
					"stack", string(debug.Stack()),
				)

				if !tw.wroteHeader {
					writeError(
						tw,
						r,
						http.StatusInternalServerError,
						"internal_error",
						"internal server error",
						false,
					)
				}
			}
		}()

		next.ServeHTTP(tw, r)
	})
}

type authFunc func(w http.ResponseWriter, r *http.Request) (clientEntry, bool)

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request, listener activity.Listener, auth authFunc) {
	if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))

		return
	}

	canonicalPath := canonicalProxyPath(r.URL.Path)
	if !isAllowedRoute(r.Method, canonicalPath) {
		s.logger.Debug(
			"rejected disallowed proxy route",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
		)
		writeError(w, r, http.StatusNotFound, "not_found", "route not allowed", false)

		return
	}

	cl, ok := auth(w, r)
	if !ok {
		return
	}

	if r.Method == http.MethodGet && canonicalPath == modelsPath {
		s.handleModels(w, r, cl)

		return
	}

	if id, ok := strings.CutPrefix(canonicalPath, modelsPath+"/"); ok && r.Method == http.MethodGet {
		s.handleModel(w, r, cl, id)

		return
	}

	if r.Method == http.MethodGet && canonicalPath == "/v1/kapi/status" {
		s.handleSelfStatus(w, cl)

		return
	}

	spec, ok := lookupInferenceRoute(r.Method, canonicalPath)
	if !ok {
		writeError(w, r, http.StatusNotFound, "not_found", "route not allowed", false)

		return
	}

	s.handleInference(w, r, cl, listener, spec)
}

func (s *Server) handleSelfStatus(w http.ResponseWriter, cl clientEntry) {
	st := s.engine.StatusForUser(cl.userID, cl.id)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(st); err != nil {
		s.logger.Warn("write self-status response failed", "error", err)
	}
}

func (s *Server) authenticateKeyRequest(w http.ResponseWriter, r *http.Request) (clientEntry, bool) {
	cl, ok := s.authenticate(r)
	if !ok {
		reason := "missing_api_key"
		if len(extractKey(r)) > 0 {
			reason = "invalid_api_key"
		}

		s.logger.Warn("rejected API key proxy request",
			"reason", reason,
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
		)

		if s.metrics != nil {
			s.metrics.RecordAuthRejected(string(activity.ListenerProxy), reason)
		}

		writeError(w, r, http.StatusUnauthorized, "invalid_api_key", "invalid or missing API key", false)

		return clientEntry{}, false
	}

	return cl, true
}

func (s *Server) writePortalAuthError(
	w http.ResponseWriter,
	r *http.Request,
	status int,
	code, reason, received string,
) {
	if status >= http.StatusInternalServerError {
		s.logger.Error("failed to provision trusted-header portal user",
			"reason", reason,
			"header", s.trustedHeader,
			"identity", received,
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
		)
	} else {
		s.logger.Warn("rejected trusted-header portal request",
			"reason", reason,
			"header", s.trustedHeader,
			"identity", received,
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
		)
	}

	if s.metrics != nil {
		s.metrics.RecordAuthRejected(string(activity.ListenerTrustedProxy), reason)
	}

	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path == "/api/v1" || strings.HasPrefix(r.URL.Path, "/api/v1/") {
		pCode := code
		pMsg := headerAuthErrorMessage(status, code)
		if status == http.StatusUnauthorized {
			pCode = "unauthorized"
			pMsg = "invalid or missing credentials"
		}
		writeError(w, r, status, pCode, pMsg, false)

		return
	}

	http.Error(w, headerAuthErrorMessage(status, code), status)
}

func isPortalRouteForProvision(method, path string) bool {
	if method != http.MethodGet {
		return false
	}

	switch path {
	case "/", "/activity", "/usage", "/connect":
		return true
	default:
		return false
	}
}

func sanitizeTransportError(err error) error {
	if err == nil {
		return nil
	}

	if ue, ok := errors.AsType[*url.Error](err); ok {
		clean := *ue
		clean.URL = config.RedactURL(ue.URL)

		return &clean
	}

	return err
}

func headerAuthErrorMessage(status int, code string) string {
	switch code {
	case "user_limit_reached":
		return "auto-provisioned user limit reached"
	case "provision_failed":
		return "failed to provision user"
	default:
		if status == http.StatusUnauthorized {
			return "unauthorized: invalid or missing trusted identity header"
		}

		return "request rejected"
	}
}

func (s *Server) authenticateHeaderRequest(w http.ResponseWriter, r *http.Request) (clientEntry, bool) {
	cl, status, code, reason, received, ok := s.authenticateHeader(r, true)
	if !ok {
		if status >= http.StatusInternalServerError {
			s.logger.Error("failed to provision trusted-header proxy user",
				"reason", reason,
				"header", s.trustedHeader,
				"identity", received,
				"method", r.Method,
				"path", r.URL.Path,
				"remote", r.RemoteAddr,
			)
		} else {
			s.logger.Warn("rejected trusted-header proxy request",
				"reason", reason,
				"header", s.trustedHeader,
				"identity", received,
				"method", r.Method,
				"path", r.URL.Path,
				"remote", r.RemoteAddr,
			)
		}

		if s.metrics != nil {
			s.metrics.RecordAuthRejected(string(activity.ListenerTrustedProxy), reason)
		}

		w.Header().Set("Cache-Control", "no-store")
		msg := headerAuthErrorMessage(status, code)
		if status == http.StatusUnauthorized {
			msg = "invalid or missing credentials"
		}
		writeError(w, r, status, code, msg, false)

		return clientEntry{}, false
	}

	return cl, true
}

func (s *Server) authenticate(r *http.Request) (clientEntry, bool) {
	rawKey := extractKey(r)
	if len(rawKey) == 0 {
		return clientEntry{}, false
	}

	for _, cl := range s.clients {
		if len(cl.key) == 0 {
			continue
		}

		if subtle.ConstantTimeCompare(rawKey, cl.key) == 1 {
			return cl, true
		}
	}

	if s.engine != nil {
		if id, ok := s.engine.AuthenticateRuntimeKey(rawKey); ok {
			return clientEntry{
				id:              id.ClientID,
				metricsClientID: policy.PortalMetricsClientLabel,
				userID:          id.UserID,
				userName:        id.UserName,
				role:            id.Role,
			}, true
		}
	}

	return clientEntry{}, false
}

func (s *Server) authenticateHeader(
	r *http.Request,
	allowProvision bool,
) (clientEntry, int, string, string, string, bool) {
	if s.trustedHeader == "" {
		return clientEntry{}, http.StatusUnauthorized, "invalid_api_key", "missing_identity_header", "", false
	}

	vals := r.Header.Values(s.trustedHeader)
	if len(vals) == 0 {
		return clientEntry{}, http.StatusUnauthorized, "invalid_api_key", "missing_identity_header", "", false
	}

	if len(vals) > 1 {
		return clientEntry{}, http.StatusUnauthorized, "invalid_api_key", "multiple_identity_headers", "", false
	}

	raw := strings.TrimSpace(vals[0])
	if raw == "" {
		return clientEntry{}, http.StatusUnauthorized, "invalid_api_key", "missing_identity_header", "", false
	}

	if cl, ok := s.identities[strings.ToLower(raw)]; ok {
		return cl, 0, "", "", "", true
	}

	if !allowProvision {
		info, ok := s.engine.LookupTrustedIdentity(raw)
		if !ok {
			return clientEntry{}, http.StatusUnauthorized, "invalid_api_key", "unknown_identity", raw, false
		}

		return clientEntry{
			id:       info.ClientID,
			userID:   info.UserID,
			userName: info.UserName,
			role:     info.Role,
		}, 0, "", "", "", true
	}

	var rawName string
	if s.trustedNameHeader != "" {
		nameVals := r.Header.Values(s.trustedNameHeader)
		if len(nameVals) == 1 {
			rawName = nameVals[0]
		}
	}

	info, err := s.engine.ResolveTrustedIdentity(raw, rawName)
	if err != nil {
		switch {
		case errors.Is(err, policy.ErrUnknownIdentity):
			return clientEntry{}, http.StatusUnauthorized, "invalid_api_key", "unknown_identity", raw, false
		case errors.Is(err, policy.ErrInvalidIdentity):
			return clientEntry{}, http.StatusUnauthorized, "invalid_api_key", "invalid_identity", raw, false
		case errors.Is(err, policy.ErrUserLimitReached):
			return clientEntry{}, http.StatusForbidden, "user_limit_reached", "user_limit_reached", raw, false
		default:
			return clientEntry{}, http.StatusServiceUnavailable, "provision_failed", "provision_failed", raw, false
		}
	}

	if info.Created {
		s.logger.Info("auto-provisioned trusted-header user",
			"user", info.UserID,
			"client", info.ClientID,
			"identity", raw,
			"remote", r.RemoteAddr,
		)
	}

	return clientEntry{
		id:       info.ClientID,
		userID:   info.UserID,
		userName: info.UserName,
		role:     info.Role,
	}, 0, "", "", "", true
}

func extractKey(r *http.Request) []byte {
	if auth := r.Header.Get("Authorization"); auth != "" {
		if scheme, token, ok := strings.Cut(auth, " "); ok && strings.EqualFold(scheme, "Bearer") {
			return []byte(strings.TrimSpace(token))
		}
	}

	if key := strings.TrimSpace(r.Header.Get("X-Api-Key")); key != "" {
		return []byte(key)
	}

	return nil
}

// discoveredModelName adds the default tag of Ollama to a name without a tag, so that the access rules of
// "llama3:latest" also apply to "llama3".
func (s *Server) discoveredModelName(model string) string {
	s.routeMu.RLock()
	defer s.routeMu.RUnlock()

	if len(s.modelRoutes[model]) > 0 {
		return model
	}

	tagged := model + ":latest"
	for _, target := range s.modelRoutes[tagged] {
		if target.upType == "ollama" {
			return tagged
		}
	}

	return model
}

func (s *Server) upstreamForModel(model string) *upstreamTarget {
	s.routeMu.RLock()
	candidates := s.modelRoutes[model]
	var selected *upstreamTarget
	for _, cand := range candidates {
		if s.upstreamHealthy[cand.id] {
			selected = cand
			break
		}
	}
	if selected == nil && len(candidates) > 0 {
		selected = candidates[0]
	}
	s.routeMu.RUnlock()

	if selected != nil {
		return selected
	}

	// Only fall back implicitly when there is a single upstream.
	if len(s.upstreams) == 1 {
		return s.upstreams[0]
	}

	return nil
}

const discoveryTimeout = 10 * time.Second

type upstreamModelsResult struct {
	target   *upstreamTarget
	models   []policy.DiscoveredModel
	rawItems []json.RawMessage
	err      error
}

func (s *Server) fetchOneUpstreamModels(ctx context.Context, target *upstreamTarget) upstreamModelsResult {
	res := upstreamModelsResult{target: target}
	fetchCtx, fetchCancel := context.WithTimeout(ctx, discoveryTimeout)
	defer fetchCancel()

	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, target.url.String()+"/v1/models", nil)
	if err != nil {
		res.err = err
		return res
	}

	if target.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+target.apiKey)
	}

	resp, err := target.httpClient.Do(req)
	if err != nil {
		res.err = err
		return res
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		res.err = fmt.Errorf("upstream /v1/models returned HTTP %d", resp.StatusCode)
		return res
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, modelsMaxBodyBytes))
	if err != nil {
		res.err = err
		return res
	}

	models, err := parseDiscoveredModels(body, target.id)
	if err != nil {
		res.err = err
		return res
	}

	res.models = models
	res.rawItems = parseRawModelItems(body)

	return res
}

func (s *Server) fetchAllModels(ctx context.Context) ([]policy.DiscoveredModel, int, error) {
	results := make([]upstreamModelsResult, len(s.upstreams))
	var wg sync.WaitGroup

	for i, target := range s.upstreams {
		wg.Go(func() {
			results[i] = s.fetchOneUpstreamModels(ctx, target)
		})
	}

	wg.Wait()

	// If caller canceled the discovery context, avoid clobbering health or cached routes.
	if ctx.Err() != nil {
		return nil, 0, ctx.Err()
	}

	candidatesByModel := make(map[string][]modelCandidate)
	modelOrder := make([]string, 0)
	healthyByID := make(map[string]bool, len(results))
	healthyCount := 0
	var lastErr error

	s.routeMu.Lock()
	for _, res := range results {
		var modelsForTarget []policy.DiscoveredModel
		isHealthy := res.err == nil
		healthyByID[res.target.id] = isHealthy

		if res.err != nil {
			cleanErr := sanitizeTransportError(res.err)
			lastErr = cleanErr
			s.engine.RecordNamedUpstreamHealth(
				res.target.id,
				res.target.name,
				res.target.upType,
				res.target.rawURL,
				false,
				0,
				cleanErr.Error(),
			)
			if res.target.upType == "llamacpp" {
				s.engine.ClearUpstreamRuntime(res.target.id)
			}
			// Preserve last-known models for failed upstreams so traffic never misroutes.
			modelsForTarget = s.lastModels[res.target.id]
		} else {
			healthyCount++
			s.engine.RecordNamedUpstreamHealth(
				res.target.id,
				res.target.name,
				res.target.upType,
				res.target.rawURL,
				true,
				len(res.models),
				"",
			)
			modelsForTarget = res.models
			s.lastModels[res.target.id] = res.models
			if res.target.upType == "llamacpp" {
				recordLlamaCPPRuntime(s.engine, res.target.id, res.models)
			}
		}

		for _, dm := range modelsForTarget {
			if _, exists := candidatesByModel[dm.ID]; !exists {
				modelOrder = append(modelOrder, dm.ID)
			}
			candidatesByModel[dm.ID] = append(candidatesByModel[dm.ID], modelCandidate{
				target:  res.target,
				model:   dm,
				healthy: isHealthy,
			})
		}
	}

	if healthyCount == 0 {
		s.upstreamHealthy = healthyByID
		s.hasHealthyModels = false
		s.routeMu.Unlock()
		return nil, 0, lastErr
	}

	routes, routeIDs, merged := s.buildMergedModelRoutes(modelOrder, candidatesByModel)

	s.modelRoutes = routes
	s.upstreamHealthy = healthyByID
	s.cachedModels = merged
	s.cachedRawItems = indexRawModelItems(results)
	s.hasHealthyModels = true
	s.engine.UpdateDiscoveredModelsWithRoutes(merged, routeIDs)
	s.routeMu.Unlock()

	return merged, healthyCount, nil
}

type modelCandidate struct {
	target  *upstreamTarget
	model   policy.DiscoveredModel
	healthy bool
}

func promotePinnedCandidate(cands []modelCandidate, pin string) {
	if pin == "" {
		return
	}
	for i := 1; i < len(cands); i++ {
		if cands[i].target.id == pin {
			pinned := cands[i]
			copy(cands[1:i+1], cands[:i])
			cands[0] = pinned
			return
		}
	}
}

func (s *Server) buildMergedModelRoutes(
	modelOrder []string,
	candidatesByModel map[string][]modelCandidate,
) (map[string][]*upstreamTarget, map[string][]string, []policy.DiscoveredModel) {
	routes := make(map[string][]*upstreamTarget, len(modelOrder))
	routeIDs := make(map[string][]string, len(modelOrder))
	merged := make([]policy.DiscoveredModel, 0, len(modelOrder))

	for _, id := range modelOrder {
		cands := candidatesByModel[id]
		promotePinnedCandidate(cands, strings.TrimSpace(s.cfg.Models[id].Upstream))

		targets := make([]*upstreamTarget, 0, len(cands))
		ids := make([]string, 0, len(cands))
		selectedIdx := 0
		var firstHealthy *modelCandidate
		for i := range cands {
			targets = append(targets, cands[i].target)
			ids = append(ids, cands[i].target.id)
			if !cands[i].healthy {
				continue
			}
			if firstHealthy == nil {
				selectedIdx = i
				firstHealthy = &cands[i]
				continue
			}
			if firstHealthy.model.ContextWindow != cands[i].model.ContextWindow ||
				!capabilitiesEqual(firstHealthy.model.Capabilities, cands[i].model.Capabilities) {
				s.logger.Warn(
					"duplicate model id has diverging metadata across healthy upstreams",
					"model", id,
					"primary_upstream", firstHealthy.target.id,
					"other_upstream", cands[i].target.id,
				)
			}
		}

		routes[id] = targets
		routeIDs[id] = ids
		merged = append(merged, cands[selectedIdx].model)
	}

	return routes, routeIDs, merged
}

func boolPtrEqual(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}

	return *a == *b
}

func capabilitiesEqual(a, b config.ModelCapabilities) bool {
	return boolPtrEqual(a.Tools, b.Tools) &&
		boolPtrEqual(a.Reasoning, b.Reasoning) &&
		boolPtrEqual(a.Vision, b.Vision)
}

func parseRawModelItems(body []byte) []json.RawMessage {
	var raw struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil
	}

	return raw.Data
}

// RefreshModels queries all configured upstreams' GET /v1/models and updates the model catalog and routing table.
func (s *Server) RefreshModels(ctx context.Context) ([]string, error) {
	merged, healthyCount, err := s.fetchAllModels(ctx)
	if healthyCount == 0 {
		return nil, err
	}

	ids := make([]string, 0, len(merged))
	for _, m := range merged {
		ids = append(ids, m.ID)
	}

	return ids, nil
}

// AllUpstreamsDiscovered reports whether every upstream has answered at least once since the start. Until then, the
// models of the missing ones are unknown and get 404.
func (s *Server) AllUpstreamsDiscovered() bool {
	s.routeMu.RLock()
	defer s.routeMu.RUnlock()

	return len(s.lastModels) == len(s.upstreams)
}

func (s *Server) discoveredModelIDs(upstreamID string) []string {
	s.routeMu.RLock()
	var ids []string
	for id, targets := range s.modelRoutes {
		for _, target := range targets {
			if target.id == upstreamID {
				ids = append(ids, id)
				break
			}
		}
	}
	s.routeMu.RUnlock()
	slices.Sort(ids)

	return ids
}

func parseDiscoveredModels(body []byte, upstreamID string) ([]policy.DiscoveredModel, error) {
	var list struct {
		Data []struct {
			ID            string          `json:"id"`
			ModelType     string          `json:"model_type"`
			Type          string          `json:"type"`
			ContextWindow int             `json:"context_window"`
			MaxModelLen   int             `json:"max_model_len"`
			ContextLength json.RawMessage `json:"context_length"`
			Meta          json.RawMessage `json:"meta"`
			Architecture  json.RawMessage `json:"architecture"`
			Status        json.RawMessage `json:"status"`
		} `json:"data"`
	}

	if err := json.Unmarshal(body, &list); err != nil {
		return nil, err
	}

	out := make([]policy.DiscoveredModel, 0, len(list.Data))
	for _, item := range list.Data {
		if item.ID == "" {
			continue
		}

		kind := config.NormalizeModelKind(item.ModelType)
		if kind == "" {
			kind = config.NormalizeModelKind(item.Type)
		}

		var caps config.ModelCapabilities
		if strings.EqualFold(strings.TrimSpace(item.ModelType), "vlm") ||
			strings.EqualFold(strings.TrimSpace(item.Type), "vlm") ||
			parseArchitectureVision(item.Architecture) {
			caps.Vision = new(true)
		}

		ctxWindow := item.ContextWindow
		ctxFixed := false
		if ctxWindow <= 0 && item.MaxModelLen > 0 {
			ctxWindow = item.MaxModelLen
			ctxFixed = true // the other fields can change when the model is loaded, e.g. on llama.cpp
		}
		if ctxWindow <= 0 {
			ctxWindow = parseOptionalPositiveInt(item.ContextLength)
		}
		if ctxWindow <= 0 {
			ctxWindow = parseLlamaCPPMetaNCtx(item.Meta)
		}
		if ctxWindow < 0 {
			ctxWindow = 0
		}

		out = append(out, policy.DiscoveredModel{
			ID:            item.ID,
			Kind:          kind,
			Upstream:      upstreamID,
			ContextWindow: ctxWindow,
			ContextFixed:  ctxFixed,
			Capabilities:  caps,
			LoadState:     parseLlamaCPPStatus(item.Status),
		})
	}

	return out, nil
}

func parseOptionalPositiveInt(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var n int
	if err := json.Unmarshal(raw, &n); err == nil && n > 0 {
		return n
	}

	return 0
}

func parseLlamaCPPMetaNCtx(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var meta struct {
		NCtx int `json:"n_ctx"`
	}
	if err := json.Unmarshal(raw, &meta); err == nil && meta.NCtx > 0 {
		return meta.NCtx
	}

	return 0
}

func parseArchitectureVision(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var arch struct {
		InputModalities []string `json:"input_modalities"`
	}
	if err := json.Unmarshal(raw, &arch); err != nil {
		return false
	}
	for _, mod := range arch.InputModalities {
		if strings.EqualFold(strings.TrimSpace(mod), "image") {
			return true
		}
	}

	return false
}

func parseLlamaCPPStatus(raw json.RawMessage) policy.ModelLoadState {
	if len(raw) == 0 {
		return ""
	}

	var status struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(raw, &status); err != nil {
		return ""
	}

	switch strings.ToLower(strings.TrimSpace(status.Value)) {
	case "loaded":
		return policy.ModelStateLoaded
	case "loading":
		return policy.ModelStateLoading
	case "unloaded":
		return policy.ModelStateUnloaded
	default:
		return ""
	}
}

func recordLlamaCPPRuntime(engine *policy.Engine, upstreamID string, models []policy.DiscoveredModel) {
	states := make(map[string]policy.ModelRuntime)
	for _, m := range models {
		if m.LoadState != "" {
			states[m.ID] = policy.ModelRuntime{State: m.LoadState}
		}
	}
	if len(states) == 0 {
		engine.ClearUpstreamRuntime(upstreamID)

		return
	}

	engine.RecordUpstreamRuntime(upstreamID, policy.UpstreamRuntime{Models: states})
}

func indexRawModelItems(results []upstreamModelsResult) map[string]map[string]json.RawMessage {
	rawByUpstream := make(map[string]map[string]json.RawMessage, len(results))
	for _, res := range results {
		if res.err != nil {
			continue
		}

		m := make(map[string]json.RawMessage, len(res.rawItems))
		for _, item := range res.rawItems {
			var meta struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(item, &meta); err != nil || meta.ID == "" {
				continue
			}
			if _, exists := m[meta.ID]; !exists {
				m[meta.ID] = item
			}
		}
		rawByUpstream[res.target.id] = m
	}

	return rawByUpstream
}

func (s *Server) defaultUpstreamID() string {
	if len(s.upstreams) > 0 {
		return s.upstreams[0].id
	}

	return "default"
}

func (s *Server) recordRequest(cl clientEntry, rec activity.Record, lease *policy.Lease) {
	if lease != nil {
		rec.QueueWait = lease.QueueWait()
		rec.QueueWaitReason = string(lease.QueueWaitReason())
		rec.Group = lease.GroupID()
	}
	if rec.Endpoint == string(usage.EndpointCountTokens) {
		return // no inference
	}

	if rec.Upstream == "" {
		rec.Upstream = s.defaultUpstreamID()
	}

	if rec.Kind == "" {
		rec.Kind = activity.KindChat
	}

	if s.activity != nil {
		rec = s.activity.Record(rec)
	}

	if s.engine != nil {
		s.engine.RecordSessionStats(rec.UserID, rec.Model, rec.At, rec.Denied, rec.InputTokens+rec.OutputTokens)
	}

	if s.metrics != nil {
		mrec := rec
		mrec.ClientID = cl.metricsClient()
		s.metrics.Record(mrec)
	}
}

func (s *Server) handleInference(
	w http.ResponseWriter,
	r *http.Request,
	cl clientEntry,
	listener activity.Listener,
	spec routeSpec,
) {
	startedAt := time.Now()

	rc := http.NewResponseController(w)
	if s.bodyReadTimeout > 0 {
		_ = rc.SetReadDeadline(time.Now().Add(s.bodyReadTimeout))
	}

	limited := http.MaxBytesReader(w, r.Body, s.cfg.Upstream.MaxBodyBytes)
	body, err := io.ReadAll(limited)
	if s.bodyReadTimeout > 0 && err == nil { // net/http reads the rest of the body before it sends an error
		_ = rc.SetReadDeadline(time.Time{})
	}
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeError(
				w,
				r,
				http.StatusRequestEntityTooLarge,
				"request_too_large",
				"request body exceeds limit",
				false,
			)

			return
		}

		var netErr net.Error
		if errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
			writeError(
				w,
				r,
				http.StatusRequestTimeout,
				"request_timeout",
				"request body read timed out",
				false,
			)

			return
		}

		writeError(w, r, http.StatusBadRequest, "invalid_request", "failed to read request body", false)

		return
	}

	meta, metaCode, metaMsg := extractInferenceMeta(spec, r.Header.Get("Content-Type"), body)
	if metaMsg != "" {
		writeError(w, r, http.StatusBadRequest, metaCode, metaMsg, false)

		return
	}

	contentType := r.Header.Get("Content-Type")
	forwardContentType := ""
	for _, prefix := range s.cfg.Upstream.StripModelPrefixes {
		if prefix == "" || !strings.HasPrefix(meta.Model, prefix) {
			continue
		}

		candidate := strings.TrimPrefix(meta.Model, prefix)
		if spec.BodyFormat == bodyFormatMultipart {
			ct, rewritten, err := usage.ReplaceMultipartModel(contentType, body, candidate)
			if err == nil {
				meta.Model = candidate
				forwardContentType = ct
				body = rewritten
			}
		} else {
			meta.Model = candidate
			body = usage.ReplaceModel(body, candidate)
		}

		break
	}

	meta.Model = s.discoveredModelName(meta.Model)
	target := s.upstreamForModel(meta.Model)
	s.runInference(
		w,
		r,
		target,
		cl,
		listener,
		spec,
		meta.Model,
		meta.Stream,
		body,
		&meta,
		forwardContentType,
		startedAt,
	)
}

func extractInferenceMeta(spec routeSpec, contentType string, body []byte) (usage.RequestMeta, string, string) {
	var (
		meta usage.RequestMeta
		err  error
	)

	invalidMsg := "invalid JSON request body"
	if spec.BodyFormat == bodyFormatMultipart {
		invalidMsg = "invalid multipart request body"
		meta.Model, err = usage.ExtractMultipartModel(contentType, body)
	} else {
		meta, err = usage.ExtractRequestMeta(body)
	}

	if err != nil {
		if errors.Is(err, usage.ErrDuplicateModelKey) {
			return meta, "invalid_request", "duplicate model key in request body"
		}

		if errors.Is(err, usage.ErrModelTooLong) {
			return meta, "invalid_model", "model name exceeds 256 bytes"
		}

		return meta, "invalid_request", invalidMsg
	}

	if meta.Model == "" {
		return meta, "missing_model", "model field is required"
	}

	if len(meta.Model) > usage.MaxModelBytes {
		return meta, "invalid_model", "model name exceeds 256 bytes"
	}

	return meta, "", ""
}

func (s *Server) rewriteInferenceBody(
	target *upstreamTarget,
	spec routeSpec,
	body []byte,
	meta *usage.RequestMeta,
) []byte {
	forwardBody := body

	injectUsage := s.cfg.Upstream.InjectStreamUsage
	if target != nil {
		injectUsage = target.injectStreamUsage
	}

	if injectUsage &&
		meta.Stream &&
		!meta.HasStreamOptions &&
		spec.AllowStreamSplice {
		forwardBody = usage.SpliceStreamOptions(forwardBody)
	}

	return forwardBody
}

func (s *Server) runInference(
	w http.ResponseWriter,
	r *http.Request,
	target *upstreamTarget,
	cl clientEntry,
	listener activity.Listener,
	spec routeSpec,
	model string,
	stream bool,
	rawBody []byte,
	meta *usage.RequestMeta,
	forwardContentType string,
	startedAt time.Time,
) {
	endpoint := spec.Endpoint
	reqCtx, cancel := context.WithCancel(r.Context())
	defer cancel()

	if target == nil {
		writeError(w, r, http.StatusNotFound, "model_not_found", fmt.Sprintf("model %q not found", model), false)

		return
	}

	opts := policy.AdmitOptions{
		ExemptConcurrency: spec.ExemptConcurrency,
		Group:             target.groupID,
		Upstream:          target.id,
		BodyBytes:         len(rawBody),
	}
	var (
		dec   policy.Decision
		lease *policy.Lease
	)
	if endpoint == usage.EndpointCountTokens {
		dec = s.engine.CheckTokenCount(cl.userID, cl.id, model, target.id)
	} else {
		dec, lease = s.engine.AdmitWait(r.Context(), cl.userID, cl.id, model, cancel, opts)
		defer func() { lease.Release() }() // the lease changes when the request goes back into the queue
	}

	var forwardBody []byte
	if dec.Allowed {
		forwardBody = s.rewriteInferenceBody(target, spec, rawBody, meta)
	}
	for dec.Allowed {
		runtimeState := string(s.engine.ModelRuntimeStateForUpstream(target.id, model))
		admittedAt := lease.StartedAt()

		resp, upErr := s.doUpstream(reqCtx, r, target, endpoint, forwardBody, forwardContentType)
		if upErr != nil {
			s.handleUpstreamError(
				w,
				r,
				target,
				cl,
				listener,
				spec,
				model,
				stream,
				runtimeState,
				startedAt,
				admittedAt,
				lease,
				upErr,
			)

			return
		}

		if slices.Contains(target.retryOnStatus, resp.StatusCode) && lease.CanRequeue() {
			_ = resp.Body.Close()
			s.logger.Info("request goes back into the queue",
				"user", cl.userName,
				"client", cl.id,
				"model", model,
				"upstream_status", resp.StatusCode,
			)
			dec, lease = lease.Requeue(r.Context())
			if dec.Allowed {
				// The upstream can still count the last finished request for a moment.
				select {
				case <-r.Context().Done():
					lease.ReleaseUnserved()
					dec = policy.ClientCanceled()
				case <-time.After(retryBackoff):
				}
			}

			continue
		}

		s.relayResponse(
			w,
			r,
			resp,
			target,
			cl,
			listener,
			spec,
			model,
			runtimeState,
			lease,
			startedAt,
			dec.ConcurrencyLimit,
			dec.ConcurrencyAvailable,
		)

		return
	}

	reasonDetail := dec.AdminMessage
	if reasonDetail == "" {
		reasonDetail = dec.Message
	}
	var waitDur time.Duration
	if dec.Reason == "client_canceled" {
		waitDur = time.Since(startedAt)
	}
	s.recordRequest(cl, activity.Record{
		Upstream:     target.id,
		Listener:     listener,
		UserID:       cl.userID,
		UserName:     cl.userName,
		ClientID:     cl.id,
		Model:        model,
		Endpoint:     string(endpoint),
		Kind:         spec.Kind,
		Stream:       stream,
		Status:       dec.HTTPStatus,
		Denied:       true,
		Reason:       dec.Reason,
		ReasonDetail: reasonDetail,
		Duration:     waitDur,
	}, nil)
	s.logger.Log(r.Context(), logLevel(endpoint), "request denied",
		"user", cl.userName,
		"client", cl.id,
		"model", model,
		"endpoint", string(endpoint),
		"status", dec.HTTPStatus,
		"reason", dec.Reason,
	)
	if dec.Reason == "client_canceled" {
		return
	}
	writeRateLimitHeaders(w, dec.ConcurrencyLimit, dec.ConcurrencyAvailable)
	if dec.RetryAfterSeconds > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(dec.RetryAfterSeconds))
	}
	noRetry := dec.NoRetry || (dec.HTTPStatus == http.StatusServiceUnavailable && dec.RetryAfterSeconds == 0)
	writeError(
		w,
		r,
		dec.HTTPStatus,
		dec.Reason,
		dec.Message,
		noRetry,
	)
}

func (s *Server) handleUpstreamError(
	w http.ResponseWriter,
	r *http.Request,
	target *upstreamTarget,
	cl clientEntry,
	listener activity.Listener,
	spec routeSpec,
	model string,
	stream bool,
	runtimeState string,
	startedAt time.Time,
	admittedAt time.Time,
	lease *policy.Lease,
	upErr error,
) {
	endpoint := spec.Endpoint
	status := http.StatusBadGateway
	code := "upstream_error"
	msg := "upstream request failed"
	writeResp := true

	if errors.Is(upErr, context.Canceled) && r.Context().Err() != nil {
		status = 499
		code = "client_canceled"
		writeResp = false
	} else if errors.Is(upErr, context.Canceled) {
		status = http.StatusServiceUnavailable
		code = "request_aborted"
		msg = "request aborted"
	} else if netErr, ok := errors.AsType[net.Error](upErr); ok && netErr.Timeout() {
		status = http.StatusGatewayTimeout
		code = "upstream_timeout"
		msg = "upstream did not answer in time"
	}

	now := time.Now()
	dur := now.Sub(startedAt)
	var leaseDur time.Duration
	if !admittedAt.IsZero() && now.After(admittedAt) {
		leaseDur = now.Sub(admittedAt)
	}
	s.recordRequest(cl, activity.Record{
		Upstream:      target.id,
		Listener:      listener,
		UserID:        cl.userID,
		UserName:      cl.userName,
		ClientID:      cl.id,
		Model:         model,
		Endpoint:      string(endpoint),
		Kind:          spec.Kind,
		Stream:        stream,
		Status:        status,
		Reason:        code,
		RuntimeState:  runtimeState,
		Duration:      dur,
		LeaseDuration: leaseDur,
	}, lease)
	if writeResp {
		writeError(w, r, status, code, msg, code == "request_aborted")
	}
}

func (s *Server) doUpstream(
	ctx context.Context,
	in *http.Request,
	up *upstreamTarget,
	endpoint usage.Endpoint,
	body []byte,
	contentType string,
) (*http.Response, error) {
	target := up.url.String() + string(endpoint)
	if in.URL.RawQuery != "" {
		target += "?" + in.URL.RawQuery
	}

	//nolint:gosec // target is pinned to the configured upstream URL plus an allowlisted endpoint path.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}

	copyHeaders(req.Header, in.Header)
	req.Header.Del("Authorization")
	req.Header.Del("X-Api-Key")
	req.Header.Del("Cookie")
	if s.trustedHeader != "" {
		req.Header.Del(s.trustedHeader)
	}
	if s.trustedNameHeader != "" {
		req.Header.Del(s.trustedNameHeader)
	}
	req.Header.Del("Content-Length")
	req.Header.Del("Accept-Encoding")

	if up.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+up.apiKey)
	}

	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	} else if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}

	//nolint:gosec // request target is pinned to the configured upstream URL.
	return up.httpClient.Do(req)
}

func (s *Server) relayResponse(
	w http.ResponseWriter,
	r *http.Request,
	resp *http.Response,
	target *upstreamTarget,
	cl clientEntry,
	listener activity.Listener,
	spec routeSpec,
	model string,
	runtimeState string,
	lease *policy.Lease,
	startedAt time.Time,
	concLimit int,
	concAvail int,
) {
	endpoint := spec.Endpoint
	defer func() { _ = resp.Body.Close() }()

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	isSSE := strings.Contains(ct, "text/event-stream")

	if isSSE {
		copyHeaders(w.Header(), resp.Header)
		writeRateLimitHeaders(w, concLimit, concAvail)
		w.WriteHeader(resp.StatusCode)
		s.relaySSE(w, r, resp, target, cl, listener, spec, model, runtimeState, lease, startedAt)

		return
	}

	if !strings.Contains(ct, "json") {
		copyHeaders(w.Header(), resp.Header)
		writeRateLimitHeaders(w, concLimit, concAvail)
		w.WriteHeader(resp.StatusCode)
		s.relayPassthrough(w, r, resp, target, cl, listener, spec, model, runtimeState, lease, startedAt)

		return
	}

	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, s.cfg.Upstream.MaxBodyBytes+1))
	if readErr != nil {
		now := time.Now()
		dur := now.Sub(startedAt)
		leaseDur := leaseDurationSince(lease, now)
		status := http.StatusBadGateway
		reason := "upstream_error"
		msg := "failed reading upstream response"
		writeResp := true
		switch {
		case errors.Is(readErr, context.Canceled) && r.Context().Err() != nil:
			status = 499
			reason = "client_canceled"
			writeResp = false
		case errors.Is(readErr, context.Canceled):
			status = http.StatusServiceUnavailable
			reason = "request_aborted"
			msg = "request aborted"
		default:
			s.logger.Error("failed reading upstream response body",
				"user", cl.userName,
				"client", cl.id,
				"model", model,
				"endpoint", string(endpoint),
				"error", readErr,
			)
		}
		s.recordRequest(cl, activity.Record{
			Upstream:      target.id,
			Listener:      listener,
			UserID:        cl.userID,
			UserName:      cl.userName,
			ClientID:      cl.id,
			Model:         model,
			Endpoint:      string(endpoint),
			Kind:          spec.Kind,
			Status:        status,
			Reason:        reason,
			RuntimeState:  runtimeState,
			Duration:      dur,
			LeaseDuration: leaseDur,
		}, lease)
		if writeResp {
			writeError(w, r, status, reason, msg, reason == "request_aborted")
		}

		return
	}

	if int64(len(respBody)) > s.cfg.Upstream.MaxBodyBytes {
		s.logger.Error("upstream response body exceeded max_body_bytes",
			"user", cl.userName,
			"client", cl.id,
			"model", model,
			"endpoint", string(endpoint),
			"limit", s.cfg.Upstream.MaxBodyBytes,
		)
		now := time.Now()
		dur := now.Sub(startedAt)
		leaseDur := leaseDurationSince(lease, now)
		s.recordRequest(cl, activity.Record{
			Upstream:      target.id,
			Listener:      listener,
			UserID:        cl.userID,
			UserName:      cl.userName,
			ClientID:      cl.id,
			Model:         model,
			Endpoint:      string(endpoint),
			Kind:          spec.Kind,
			Status:        http.StatusBadGateway,
			Reason:        "upstream_response_too_large",
			RuntimeState:  runtimeState,
			Duration:      dur,
			LeaseDuration: leaseDur,
		}, lease)
		writeError(w, r, http.StatusBadGateway, "upstream_response_too_large", "upstream response too large", false)

		return
	}

	copyHeaders(w.Header(), resp.Header)
	w.Header().Del("Content-Length")
	writeRateLimitHeaders(w, concLimit, concAvail)
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(target.streamWriteTimeout))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBody)

	sum := usage.ParseJSONUsage(endpoint, respBody)
	now := time.Now()
	dur := now.Sub(startedAt)
	durSec := dur.Seconds()
	leaseDur := leaseDurationSince(lease, now)
	recReason := ""
	if resp.StatusCode >= http.StatusBadRequest {
		recReason = activity.ClassifyHTTPStatusReason(resp.StatusCode)
	}
	s.recordRequest(cl, activity.Record{
		Upstream:        target.id,
		Listener:        listener,
		UserID:          cl.userID,
		UserName:        cl.userName,
		ClientID:        cl.id,
		Model:           model,
		Endpoint:        string(endpoint),
		Kind:            spec.Kind,
		Status:          resp.StatusCode,
		Reason:          recReason,
		RuntimeState:    runtimeState,
		Duration:        dur,
		LeaseDuration:   leaseDur,
		HasUsage:        sum.HasUsage,
		InputTokens:     sum.InputTokens,
		CacheReadTokens: sum.CacheReadTokens,
		OutputTokens:    sum.OutputTokens,
	}, lease)
	if resp.StatusCode >= http.StatusInternalServerError {
		s.logger.Error("upstream returned 5xx response",
			"user", cl.userName,
			"client", cl.id,
			"model", model,
			"endpoint", string(endpoint),
			"status", resp.StatusCode,
		)
	} else if spec.ExpectsTokenUsage && resp.StatusCode == http.StatusOK && sum.InputTokens == 0 && sum.OutputTokens == 0 {
		s.logger.Warn("completed inference response reported zero tokens",
			"user", cl.userName,
			"client", cl.id,
			"model", model,
			"endpoint", string(endpoint),
			"stream", false,
		)
	}
	s.logger.Log(r.Context(), logLevel(endpoint), "inference completed",
		"user", cl.userName,
		"client", cl.id,
		"model", model,
		"endpoint", string(endpoint),
		"status", resp.StatusCode,
		"stream", false,
		"input_tokens", sum.InputTokens,
		"cached_tokens", sum.CacheReadTokens,
		"output_tokens", sum.OutputTokens,
		"duration_ms", int64(durSec*1000),
	)
}

// logLevel is lower for token counts, because clients send many of them at once.
func logLevel(endpoint usage.Endpoint) slog.Level {
	if endpoint == usage.EndpointCountTokens {
		return slog.LevelDebug
	}

	return slog.LevelInfo
}

func copyHeaders(dst, src http.Header) {
	for k, vals := range src {
		if isHopByHop(k) {
			continue
		}

		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func isHopByHop(h string) bool {
	switch strings.ToLower(h) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailers", "transfer-encoding", "upgrade", "host":
		return true
	default:
		return false
	}
}

func writeRateLimitHeaders(w http.ResponseWriter, limit, avail int) {
	if limit <= 0 {
		return
	}

	w.Header().Set("Ratelimit-Policy", fmt.Sprintf("\"inference\";q=%d;qu=\"concurrent-requests\"", limit))
	w.Header().Set("Ratelimit", fmt.Sprintf("\"inference\";a=%d", max(avail, 0)))
}

// writeError writes an error in the format of the API which the request path belongs to.
func writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string, noRetry bool) {
	w.Header().Set("Content-Type", "application/json")
	if noRetry {
		w.Header().Set("X-Should-Retry", "false")
	}

	w.WriteHeader(status)

	var payload any
	if isAnthropicPath(canonicalProxyPath(r.URL.Path)) {
		payload = anthropicError(status, code, msg)
	} else {
		payload = openAIError(status, code, msg)
	}

	if err := json.NewEncoder(w).Encode(payload); err != nil {
		return
	}
}

func openAIError(status int, code, msg string) any {
	return map[string]any{
		"error": map[string]string{"message": msg, "type": errorTypeForStatus(status, code), "code": code},
	}
}

func anthropicError(status int, code, msg string) any {
	return map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    anthropicErrorType(status, code),
			"message": msg,
			"details": map[string]string{"error_code": code},
		},
	}
}

func anthropicErrorType(status int, code string) string {
	switch {
	case status == http.StatusUnauthorized:
		return "authentication_error"
	case status == http.StatusForbidden:
		return "permission_error"
	case status == http.StatusNotFound:
		return "not_found_error"
	case status == http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case status == http.StatusTooManyRequests:
		return "rate_limit_error"
	case status == http.StatusGatewayTimeout:
		return "timeout_error"
	case code == "server_busy":
		return "overloaded_error"
	case status >= http.StatusInternalServerError:
		return "api_error"
	default:
		return "invalid_request_error"
	}
}

func errorTypeForStatus(status int, code string) string {
	switch status {
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestTimeout, http.StatusRequestEntityTooLarge:
		return "invalid_request_error"
	case http.StatusForbidden:
		return "access_denied"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusServiceUnavailable:
		if code == "server_busy" {
			return "server_error"
		}

		return "access_denied"
	default:
		return "server_error"
	}
}

func leaseDurationSince(lease *policy.Lease, now time.Time) time.Duration {
	if lease == nil {
		return 0
	}
	started := lease.StartedAt()
	if started.IsZero() || !now.After(started) {
		return 0
	}

	return now.Sub(started)
}

func (s *Server) relayPassthrough(
	w http.ResponseWriter,
	r *http.Request,
	resp *http.Response,
	target *upstreamTarget,
	cl clientEntry,
	listener activity.Listener,
	spec routeSpec,
	model string,
	runtimeState string,
	lease *policy.Lease,
	startedAt time.Time,
) {
	rc := http.NewResponseController(w)
	buf := make([]byte, streamBufSize)

	var (
		upstreamErr error
		writeErr    error
	)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			_ = rc.SetWriteDeadline(time.Now().Add(target.streamWriteTimeout))
			if _, wErr := w.Write(buf[:n]); wErr != nil {
				writeErr = wErr

				break
			}
			if fErr := rc.Flush(); fErr != nil && !errors.Is(fErr, http.ErrNotSupported) {
				writeErr = fErr

				break
			}
		}

		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				upstreamErr = readErr
			}

			break
		}
	}

	status, errReason := classifySSEOutcome(resp.StatusCode, r.Context().Err(), writeErr, upstreamErr, false)
	now := time.Now()
	s.recordRequest(cl, activity.Record{
		Upstream:      target.id,
		Listener:      listener,
		UserID:        cl.userID,
		UserName:      cl.userName,
		ClientID:      cl.id,
		Model:         model,
		Endpoint:      string(spec.Endpoint),
		Kind:          spec.Kind,
		Status:        status,
		Reason:        errReason,
		RuntimeState:  runtimeState,
		Duration:      now.Sub(startedAt),
		LeaseDuration: leaseDurationSince(lease, now),
	}, lease)
	if upstreamErr != nil {
		panic(http.ErrAbortHandler)
	}
}

func (s *Server) relaySSE(
	w http.ResponseWriter,
	r *http.Request,
	resp *http.Response,
	target *upstreamTarget,
	cl clientEntry,
	listener activity.Listener,
	spec routeSpec,
	model string,
	runtimeState string,
	lease *policy.Lease,
	startedAt time.Time,
) {
	endpoint := spec.Endpoint
	rc := http.NewResponseController(w)
	obs := usage.NewStreamObserver(endpoint, time.Now)
	buf := make([]byte, streamBufSize)

	var (
		upstreamErr error
		writeErr    error
	)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			obs.Feed(chunk)
			lease.UpdateStreamProgress(obs.Progress())
			_ = rc.SetWriteDeadline(time.Now().Add(target.streamWriteTimeout))

			if _, wErr := w.Write(chunk); wErr != nil {
				writeErr = wErr

				break
			}

			if fErr := rc.Flush(); fErr != nil && !errors.Is(fErr, http.ErrNotSupported) {
				writeErr = fErr

				break
			}
		}

		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				upstreamErr = readErr
			}

			break
		}
	}

	sum := obs.Finish()
	ttftStart := lease.StartedAt()
	if ttftStart.IsZero() {
		ttftStart = startedAt
	}
	var ttft time.Duration
	if !sum.FirstTokenAt.IsZero() && sum.FirstTokenAt.After(ttftStart) {
		ttft = sum.FirstTokenAt.Sub(ttftStart)
	}
	ttftSec := ttft.Seconds()

	clientErr := r.Context().Err()
	if sum.Completed && writeErr == nil && clientErr != nil {
		clientErr, upstreamErr = nil, nil // the client had the complete answer before it disconnected
	}

	status, errReason := classifySSEOutcome(resp.StatusCode, clientErr, writeErr, upstreamErr, sum.StreamError)
	now := time.Now()
	dur := now.Sub(startedAt)
	durSec := dur.Seconds()
	s.recordRequest(cl, activity.Record{
		Upstream:        target.id,
		Listener:        listener,
		UserID:          cl.userID,
		UserName:        cl.userName,
		ClientID:        cl.id,
		Model:           model,
		Endpoint:        string(endpoint),
		Kind:            spec.Kind,
		Stream:          true,
		Status:          status,
		Reason:          errReason,
		RuntimeState:    runtimeState,
		Duration:        dur,
		LeaseDuration:   leaseDurationSince(lease, now),
		TTFT:            ttft,
		DecodeSeconds:   sum.DecodeSeconds(),
		HasUsage:        sum.HasUsage,
		InputTokens:     sum.InputTokens,
		CacheReadTokens: sum.CacheReadTokens,
		OutputTokens:    sum.OutputTokens,
	}, lease)
	if upstreamErr != nil {
		if errReason == "stream_interrupted" {
			s.logger.Error("upstream SSE stream interrupted",
				"user", cl.userName,
				"client", cl.id,
				"model", model,
				"endpoint", string(endpoint),
				"error", upstreamErr,
			)
		}

		panic(http.ErrAbortHandler)
	}
	if sum.StreamError {
		s.logger.Warn("upstream SSE error event",
			"user", cl.userName,
			"client", cl.id,
			"model", model,
			"endpoint", string(endpoint),
			"reason", "upstream_stream_error",
		)
	} else if spec.ExpectsTokenUsage && status == http.StatusOK && sum.InputTokens == 0 && sum.OutputTokens == 0 {
		s.logger.Warn("completed inference response reported zero tokens",
			"user", cl.userName,
			"client", cl.id,
			"model", model,
			"endpoint", string(endpoint),
			"stream", true,
		)
	}
	s.logger.Info("inference completed",
		"user", cl.userName,
		"client", cl.id,
		"model", model,
		"endpoint", string(endpoint),
		"status", status,
		"stream", true,
		"input_tokens", sum.InputTokens,
		"cached_tokens", sum.CacheReadTokens,
		"output_tokens", sum.OutputTokens,
		"ttft_ms", int64(ttftSec*1000),
		"duration_ms", int64(durSec*1000),
	)
}

func classifySSEOutcome(respStatus int, reqCtxErr, writeErr, upstreamErr error, streamErr bool) (int, string) {
	if reqCtxErr != nil || writeErr != nil {
		return 499, "client_canceled"
	}

	if respStatus == http.StatusOK && streamErr {
		return http.StatusBadGateway, "upstream_stream_error"
	}

	if upstreamErr != nil {
		if errors.Is(upstreamErr, context.Canceled) {
			return http.StatusServiceUnavailable, "request_aborted"
		}

		return http.StatusBadGateway, "stream_interrupted"
	}

	return respStatus, ""
}
