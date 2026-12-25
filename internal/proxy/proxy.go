package proxy

import (
	"bytes"
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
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
	// Queue keepalives for streaming requests: silent for the first
	// queueKeepaliveInitial, then one SSE comment every
	// queueKeepaliveInterval until the request leaves the queue.
	queueKeepaliveInitial  = 2 * time.Minute
	queueKeepaliveInterval = 10 * time.Second
	queueKeepaliveComment  = ": keepalive\n\n"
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
	cfg               config.Config   // of the config files, see SetUpstreams for the part which changes
	background        context.Context //nolint:containedctx // of the polling, also for upstreams which are added later
	upstreams         []*upstreamTarget
	modelsMu          sync.RWMutex
	lastModels        map[string]upstreamModels // by upstream, only those which have answered
	failing           map[string]bool           // by upstream
	askAgainMu        sync.Mutex
	askedAgainAt      time.Time
	engine            *policy.Engine
	metrics           *metrics.Collector
	activity          *activity.Store
	logger            *slog.Logger
	clients           []clientEntry
	trustedHeader     string
	trustedNameHeader string
	portal            func(http.ResponseWriter, *http.Request, TrustedIdentity)
	bodyReadTimeout   time.Duration
	// Test-only overrides for queue keepalive timings (see export_test.go).
	queueKeepaliveInitial  time.Duration
	queueKeepaliveInterval time.Duration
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
	if logger == nil {
		logger = slog.Default()
	}

	entries := make([]clientEntry, 0, len(cfg.Clients))
	for cid, cl := range cfg.Clients {
		usr := cfg.Users[cl.User]
		entries = append(entries, clientEntry{
			id:         cid,
			userID:     cl.User,
			userName:   usr.Name,
			role:       usr.Role,
			key:        []byte(strings.TrimSpace(cl.Key)),
			modelKinds: slices.Clone(cl.ModelKinds),
		})
	}

	var trustedHeader string
	if h := strings.TrimSpace(cfg.TrustedHeader); h != "" {
		trustedHeader = http.CanonicalHeaderKey(h)
	}
	var trustedNameHeader string
	if h := strings.TrimSpace(cfg.TrustedNameHeader); h != "" {
		trustedNameHeader = http.CanonicalHeaderKey(h)
	}

	s := &Server{
		cfg:                    cfg,
		lastModels:             make(map[string]upstreamModels),
		failing:                make(map[string]bool),
		engine:                 engine,
		metrics:                col,
		activity:               store,
		logger:                 logger,
		clients:                entries,
		trustedHeader:          trustedHeader,
		trustedNameHeader:      trustedNameHeader,
		bodyReadTimeout:        defaultBodyReadTimeout,
		queueKeepaliveInitial:  queueKeepaliveInitial,
		queueKeepaliveInterval: queueKeepaliveInterval,
	}
	if err := s.SetUpstreams(engine.Config().ResolvedUpstreams()); err != nil {
		return nil, err
	}

	return s, nil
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

// lockedResponseWriter serializes writes after a queue keepalive has
// committed a 200, so relay and error output cannot race each other.
type lockedResponseWriter struct {
	sync.Mutex
	http.ResponseWriter
}

func (w *lockedResponseWriter) WriteHeader(code int) {
	w.Lock()
	defer w.Unlock()
	w.ResponseWriter.WriteHeader(code)
}

func (w *lockedResponseWriter) Write(p []byte) (int, error) {
	w.Lock()
	defer w.Unlock()

	return w.ResponseWriter.Write(p)
}

func (w *lockedResponseWriter) Flush() {
	w.Lock()
	defer w.Unlock()
	// Delegate through the Unwrap chain (e.g. statusTrackWriter) so the
	// flush reaches the underlying writer, not just the immediate wrapper.
	for cur := w.ResponseWriter; cur != nil; {
		if f, ok := cur.(http.Flusher); ok {
			f.Flush()

			return
		}
		u, ok := cur.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		next := u.Unwrap()
		if next == cur || next == nil {
			return
		}
		cur = next
	}
}

func (w *lockedResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// queueKeepalive sends SSE comments while a streaming request waits in
// the queue. It writes nothing (including headers) for the first
// initial duration; after that it commits 200 with SSE headers and
// writes one comment every interval until stop is called.
type queueKeepalive struct {
	w         http.ResponseWriter
	mu        sync.Mutex
	committed bool
	stopped   bool
	stopCh    chan struct{}
	doneCh    chan struct{}
	initial   time.Duration
	interval  time.Duration
}

func startQueueKeepalive(
	w http.ResponseWriter,
	initial, interval time.Duration,
	alreadyCommitted bool,
) *queueKeepalive {
	k := &queueKeepalive{
		w:         w,
		stopCh:    make(chan struct{}),
		doneCh:    make(chan struct{}),
		initial:   initial,
		interval:  interval,
		committed: alreadyCommitted,
	}
	go k.run()

	return k
}

func (k *queueKeepalive) run() {
	defer close(k.doneCh)
	timer := time.NewTimer(k.initial)
	defer timer.Stop()

	select {
	case <-k.stopCh:
		return
	case <-timer.C:
	}

	k.writeComment()

	if k.interval <= 0 {
		<-k.stopCh

		return
	}
	ticker := time.NewTicker(k.interval)
	defer ticker.Stop()
	for {
		select {
		case <-k.stopCh:
			return
		case <-ticker.C:
			k.writeComment()
		}
	}
}

func (k *queueKeepalive) writeComment() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.stopped {
		return
	}
	if !k.committed {
		k.w.Header().Set("Content-Type", "text/event-stream")
		k.w.Header().Set("Cache-Control", "no-cache")
		k.w.WriteHeader(http.StatusOK)
		k.committed = true
	}
	_, _ = k.w.Write([]byte(queueKeepaliveComment))
	_ = http.NewResponseController(k.w).Flush()
}

// stop ends the helper and waits for any in-flight write to finish.
// The stopped flag is set before stopCh is closed, under the same lock
// writeComment holds, so no new comment can start after stop is called
// even when a timer or ticker fires at the same moment.
func (k *queueKeepalive) stop() bool {
	k.mu.Lock()
	if !k.stopped {
		k.stopped = true
		close(k.stopCh)
	}
	k.mu.Unlock()
	<-k.doneCh
	k.mu.Lock()
	defer k.mu.Unlock()

	return k.committed
}

func (s *Server) admitWithKeepalive(
	w http.ResponseWriter,
	r *http.Request,
	cl clientEntry,
	model string,
	cancel context.CancelFunc,
	opts policy.AdmitOptions,
	stream bool,
) (policy.Decision, *policy.Lease, bool) {
	if !stream {
		dec, lease := s.engine.AdmitWait(r.Context(), cl.userID, cl.id, model, cancel, opts)

		return dec, lease, false
	}
	k := startQueueKeepalive(w, s.queueKeepaliveInitial, s.queueKeepaliveInterval, false)
	dec, lease := s.engine.AdmitWait(r.Context(), cl.userID, cl.id, model, cancel, opts)
	committed := k.stop()

	return dec, lease, committed
}

func (s *Server) requeueWithKeepalive(
	ctx context.Context,
	w http.ResponseWriter,
	lease *policy.Lease,
	stream bool,
	alreadyCommitted bool,
) (policy.Decision, *policy.Lease, bool) {
	if !stream {
		dec, l := lease.Requeue(ctx)

		return dec, l, false
	}
	k := startQueueKeepalive(w, s.queueKeepaliveInitial, s.queueKeepaliveInterval, alreadyCommitted)
	dec, l := lease.Requeue(ctx)
	committed := k.stop()

	return dec, l, committed
}

// writeCommittedError writes an error as an SSE event on an already
// committed 200 stream, using the same payload as writeError.
func writeCommittedError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	var payload any
	if isAnthropicPath(canonicalProxyPath(r.URL.Path)) {
		payload = anthropicError(status, code, msg)
	} else {
		payload = openAIError(status, code, msg)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
	_ = http.NewResponseController(w).Flush()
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

	if id, isModel := strings.CutPrefix(canonicalPath, modelsPath+"/"); isModel && r.Method == http.MethodGet {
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

func parseDiscoveredModels(body []byte, upstreamID string) ([]policy.DiscoveredModel, error) {
	var list struct {
		Data []struct {
			ID            string          `json:"id"`
			ModelType     string          `json:"model_type"`
			Type          string          `json:"type"`
			ContextWindow int             `json:"context_window"`
			MaxModelLen   int             `json:"max_model_len"`
			MaxInput      json.RawMessage `json:"max_input_tokens"`     // Anthropic
			MaxOutput     json.RawMessage `json:"max_tokens"`           // Anthropic
			TopProvider   json.RawMessage `json:"top_provider"`         // OpenRouter
			Parameters    json.RawMessage `json:"supported_parameters"` // OpenRouter
			Capabilities  json.RawMessage `json:"capabilities"`         // Anthropic
			ContextLength json.RawMessage `json:"context_length"`
			Meta          json.RawMessage `json:"meta"`
			Architecture  json.RawMessage `json:"architecture"`
			Status        json.RawMessage `json:"status"`
		} `json:"data"`
	}

	if err := json.Unmarshal(body, &list); err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if _ = json.Unmarshal(body, &fields); fields["data"] == nil { // Ollama without models answers null
		return nil, errNoModelList
	}

	out := make([]policy.DiscoveredModel, 0, len(list.Data))
	seen := make(map[string]bool, len(list.Data))
	for _, item := range list.Data {
		if item.ID == "" || seen[item.ID] {
			continue
		}
		seen[item.ID] = true

		kind := config.NormalizeModelKind(item.ModelType)
		if kind == "" {
			kind = config.NormalizeModelKind(item.Type)
		}

		if outputs, _ := jsonStrings(
			jsonObject(item.Architecture)["output_modalities"],
		); kind == "" &&
			len(outputs) > 0 {
			kind = config.NormalizeModelKind(outputs[0])
			if slices.Contains(outputs, "text") {
				kind = string(config.ModelKindChat)
			}
		}

		var caps config.ModelCapabilities
		if strings.EqualFold(strings.TrimSpace(item.ModelType), "vlm") ||
			strings.EqualFold(strings.TrimSpace(item.Type), "vlm") ||
			parseArchitectureVision(item.Architecture) {
			caps.Vision = new(true)
		}
		caps = caps.MergeDefaults(parseReportedCapabilities(item.Parameters, item.Capabilities))

		ctxWindow := item.ContextWindow
		if ctxWindow <= 0 && item.MaxModelLen > 0 {
			ctxWindow = item.MaxModelLen
		}
		if ctxWindow <= 0 {
			ctxWindow = parseOptionalPositiveInt(item.ContextLength)
		}
		if ctxWindow <= 0 {
			ctxWindow = parseLlamaCPPMetaNCtx(item.Meta)
		}
		if ctxWindow <= 0 {
			ctxWindow = parseOptionalPositiveInt(item.MaxInput)
		}
		if ctxWindow < 0 {
			ctxWindow = 0
		}

		out = append(out, policy.DiscoveredModel{
			ID:            config.ModelID(upstreamID, item.ID),
			Kind:          kind,
			ContextWindow: ctxWindow,
			MaxOutputTokens: cmp.Or(
				parseOptionalPositiveInt(item.MaxOutput),
				parseOptionalPositiveInt(jsonObject(item.TopProvider)["max_completion_tokens"]),
			),
			Capabilities: caps,
			LoadState:    parseLlamaCPPStatus(item.Status),
		})
	}

	return out, nil
}

// parseReportedCapabilities reads what OpenRouter and Anthropic report about a model.
func parseReportedCapabilities(parameters, capabilities json.RawMessage) config.ModelCapabilities {
	var caps config.ModelCapabilities
	if params, ok := jsonStrings(parameters); ok {
		if slices.Contains(params, "tools") {
			caps.Tools = new(true)
		}
		if slices.Contains(params, "reasoning") {
			caps.Reasoning = new(true)
		}
	}
	supported := jsonObject(capabilities)
	isSupported := func(name string) bool {
		return string(jsonObject(supported[name])["supported"]) == "true"
	}
	if isSupported("image_input") {
		caps.Vision = new(true)
	}
	if isSupported("thinking") {
		caps.Reasoning = new(true)
	}

	return caps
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
			_, name := config.SplitModelID(m.ID)
			states[name] = policy.ModelRuntime{State: m.LoadState}
		}
	}
	if len(states) == 0 {
		engine.ClearUpstreamRuntime(upstreamID)

		return
	}

	engine.RecordUpstreamRuntime(upstreamID, policy.UpstreamRuntime{Models: states})
}

func (s *Server) recordRequest(cl clientEntry, rec activity.Record) {
	if rec.Endpoint == string(usage.EndpointCountTokens) {
		return // no inference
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
		if rec.Upstream == "" {
			mrec.Model = "" // clients can send any name, and each one would be a new time series
		}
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

	limited := http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes)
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

	if spec.BodyFormat == bodyFormatMultipart && isJSON(r.Header.Get("Content-Type")) {
		spec.BodyFormat = bodyFormatJSON // some providers accept links or base64 instead of a file
	}

	meta, metaCode, metaMsg := extractInferenceMeta(spec, r.Header.Get("Content-Type"), body)
	if metaMsg != "" {
		writeError(w, r, http.StatusBadRequest, metaCode, metaMsg, false)

		return
	}

	model, err := s.lookupModel(r.Context(), cl.userID, meta.Model)
	if err != nil {
		s.recordUnknownModel(cl, listener, spec, meta, err)
		writeLookupError(w, r, meta.Model, err)

		return
	}

	upstreamID, name := config.SplitModelID(model)
	target := s.upstream(upstreamID)
	if target == nil { // removed a moment ago
		writeLookupError(w, r, meta.Model, policy.ErrUnknownModel)

		return
	}
	if target.hasAccount() && spec.BodyFormat == bodyFormatJSON {
		others, otherErr := usage.OtherModels(body)
		if otherErr != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", otherErr.Error(), false)

			return
		}
		other, lookupErr := s.lookupOtherModels(r.Context(), cl.userID, upstreamID, others)
		if lookupErr != nil {
			s.recordUnknownModel(cl, listener, spec, meta, lookupErr)
			writeLookupError(w, r, other, lookupErr)

			return
		}
	}
	forwardContentType := ""
	if name != meta.Model {
		if spec.BodyFormat == bodyFormatMultipart {
			forwardContentType, body, err = usage.ReplaceMultipartModel(r.Header.Get("Content-Type"), body, name)
			if err != nil {
				writeError(w, r, http.StatusBadRequest, "invalid_request", "invalid multipart request body", false)

				return
			}
		} else {
			body = usage.ReplaceModel(body, name)
		}
	}

	s.runInference(
		w,
		r,
		target,
		cl,
		listener,
		spec,
		model,
		meta.Stream,
		body,
		&meta,
		forwardContentType,
		startedAt,
	)
}

// lookupOtherModels checks the models which a request names besides the main one, and returns the name of the first one
// which the user may not use. A provider would run them without asking kapi.
func (s *Server) lookupOtherModels(ctx context.Context, userID, upstreamID string, names []string) (string, error) {
	for _, name := range names {
		if _, err := s.lookupModel(ctx, userID, config.ModelID(upstreamID, name)); err != nil {
			return name, err
		}
	}

	return "", nil
}

func isJSON(contentType string) bool {
	mediaType, _, _ := mime.ParseMediaType(contentType)

	return mediaType == "application/json"
}

func writeLookupError(w http.ResponseWriter, r *http.Request, name string, err error) {
	if errors.Is(err, policy.ErrUpstreamUnknown) {
		writeError(w, r, http.StatusBadGateway, "upstream_error", "upstream unreachable", false)

		return
	}
	writeError(w, r, http.StatusNotFound, policy.ReasonModelNotFound, policy.ModelNotFoundMessage(name), false)
}

// recordUnknownModel records the name which the client sent. Only the detail, which only admins see, tells whether the
// model exists.
func (s *Server) recordUnknownModel(
	cl clientEntry, listener activity.Listener, spec routeSpec, meta usage.RequestMeta, err error,
) {
	if errors.Is(err, policy.ErrUpstreamUnknown) {
		return
	}
	s.recordRequest(cl, activity.Record{
		Listener:     listener,
		UserID:       cl.userID,
		UserName:     cl.userName,
		ClientID:     cl.id,
		Model:        meta.Model,
		Endpoint:     string(spec.Endpoint),
		Kind:         spec.Kind,
		Stream:       meta.Stream,
		Status:       http.StatusNotFound,
		Denied:       true,
		Reason:       policy.ReasonModelNotFound,
		ReasonDetail: err.Error(),
	})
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

func rewriteInferenceBody(
	target *upstreamTarget,
	spec routeSpec,
	body []byte,
	meta *usage.RequestMeta,
) []byte {
	if *target.cfg.InjectStreamUsage &&
		meta.Stream &&
		!meta.HasStreamOptions &&
		spec.AllowStreamSplice {
		return usage.SpliceStreamOptions(body)
	}

	return body
}

// waitRetryBackoff waits before a requeued request runs again, because
// the upstream can still count the last finished request for a moment.
func waitRetryBackoff(ctx context.Context, lease *policy.Lease, dec policy.Decision) policy.Decision {
	select {
	case <-ctx.Done():
		lease.ReleaseUnserved()

		return policy.ClientCanceled()
	case <-time.After(retryBackoff):
	}

	return dec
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

	opts := policy.AdmitOptions{
		ExemptConcurrency: spec.ExemptConcurrency,
		BodyBytes:         len(rawBody),
	}
	var (
		dec       policy.Decision
		lease     *policy.Lease
		committed bool
	)
	if endpoint == usage.EndpointCountTokens {
		dec = s.engine.CheckTokenCount(cl.userID, cl.id, model)
	} else {
		dec, lease, committed = s.admitWithKeepalive(w, r, cl, model, cancel, opts, stream)
		defer func() { lease.Release() }() // the lease changes when the request goes back into the queue
	}
	outWriter := w
	if committed {
		outWriter = &lockedResponseWriter{ResponseWriter: w}
	}

	var forwardBody []byte
	if dec.Allowed {
		if current := s.upstream(target.id); current != nil { // an admin can change it while the request waits
			target = current
		}
		forwardBody = rewriteInferenceBody(target, spec, rawBody, meta)
	}
	for dec.Allowed {
		runtimeState := string(s.engine.ModelRuntimeState(model))
		admittedAt := lease.StartedAt()

		resp, upErr := s.doUpstream(reqCtx, r, target, endpoint, forwardBody, forwardContentType)
		if upErr != nil {
			s.handleUpstreamError(
				outWriter,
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
				upErr,
				committed,
			)

			return
		}

		if slices.Contains(target.cfg.RetryOnStatus, resp.StatusCode) && lease.CanRequeue() {
			_ = resp.Body.Close()
			s.logger.Info("request goes back into the queue",
				"user", cl.userName,
				"client", cl.id,
				"model", model,
				"upstream_status", resp.StatusCode,
			)
			var requeued bool
			dec, lease, requeued = s.requeueWithKeepalive(r.Context(), w, lease, stream, committed)
			if requeued {
				committed = true
				outWriter = &lockedResponseWriter{ResponseWriter: w}
			}
			if dec.Allowed {
				dec = waitRetryBackoff(r.Context(), lease, dec)
			}

			continue
		}

		if problem := findUpstreamProblem(target, resp); problem != nil {
			_ = resp.Body.Close()
			s.handleUpstreamProblem(
				outWriter,
				r,
				resp,
				problem,
				target,
				cl,
				listener,
				spec,
				model,
				stream,
				runtimeState,
				startedAt,
				admittedAt,
				committed,
			)

			return
		}

		s.relayResponse(
			outWriter,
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
			committed,
		)

		return
	}

	reasonDetail := dec.AdminMessage
	if reasonDetail == "" {
		reasonDetail = dec.Message
	}
	if dec.Reason == policy.ReasonModelNotFound { // an admin has changed the access while the request waited
		denied := errors.New(reasonDetail)
		s.recordUnknownModel(cl, listener, spec, *meta, denied)
		if committed {
			writeCommittedError(outWriter, r, dec.HTTPStatus, dec.Reason, policy.ModelNotFoundMessage(meta.Model))

			return
		}
		writeLookupError(w, r, meta.Model, denied)

		return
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
	})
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
	if committed {
		writeCommittedError(outWriter, r, dec.HTTPStatus, dec.Reason, dec.Message)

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
	upErr error,
	committed bool,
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
		code = "request_canceled"
		msg = "an admin canceled the request"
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
	})
	if writeResp {
		if committed {
			writeCommittedError(w, r, status, code, msg)
		} else {
			writeError(w, r, status, code, msg, code == "request_canceled")
		}
	}
}

// handleUpstreamProblem answers with an own text, because the client cannot solve the problem and the text of the
// upstream can tell something about the account of kapi.
func (s *Server) handleUpstreamProblem(
	w http.ResponseWriter,
	r *http.Request,
	resp *http.Response,
	problem *upstreamProblem,
	target *upstreamTarget,
	cl clientEntry,
	listener activity.Listener,
	spec routeSpec,
	model string,
	stream bool,
	runtimeState string,
	startedAt time.Time,
	admittedAt time.Time,
	committed bool,
) {
	s.logger.Warn("upstream refused a request",
		"upstream", target.id,
		"user", cl.userName,
		"client", cl.id,
		"model", model,
		"upstream_status", resp.StatusCode,
		"problem", problem.admin,
	)
	now := time.Now()
	var leaseDur time.Duration
	if !admittedAt.IsZero() {
		leaseDur = now.Sub(admittedAt)
	}
	s.recordRequest(cl, activity.Record{
		Upstream:      target.id,
		Listener:      listener,
		UserID:        cl.userID,
		UserName:      cl.userName,
		ClientID:      cl.id,
		Model:         model,
		Endpoint:      string(spec.Endpoint),
		Kind:          spec.Kind,
		Stream:        stream,
		Status:        problem.status,
		Reason:        problem.code,
		ReasonDetail:  problem.admin,
		RuntimeState:  runtimeState,
		Duration:      now.Sub(startedAt),
		LeaseDuration: leaseDur,
	})
	if committed {
		writeCommittedError(w, r, problem.status, problem.code, problem.client)

		return
	}
	if problem.status == http.StatusTooManyRequests {
		copySelectedHeaders(w.Header(), resp.Header, []string{"Retry-After", "Retry-After-Ms"})
	}
	writeError(w, r, problem.status, problem.code, problem.client, !problem.canRetry)
}

func (s *Server) doUpstream(
	ctx context.Context,
	in *http.Request,
	up *upstreamTarget,
	endpoint usage.Endpoint,
	body []byte,
	contentType string,
) (*http.Response, error) {
	target := up.apiBase + strings.TrimPrefix(string(endpoint), "/v1")
	if in.URL.RawQuery != "" {
		target += "?" + in.URL.RawQuery
	}

	//nolint:gosec // target is pinned to the configured upstream URL plus an allowlisted endpoint path.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}

	copySelectedHeaders(req.Header, in.Header, requestHeaders)
	up.authorize(req)

	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	} else if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}

	//nolint:gosec // request target is pinned to the configured upstream URL.
	return up.httpClient.Do(req)
}

// relayCommittedUpstreamError handles an upstream HTTP error after a
// queue keepalive has committed a 200: the client gets an SSE error
// event instead of the raw upstream body, while activity still
// records the real upstream status and reason.
func (s *Server) relayCommittedUpstreamError(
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
	reason := activity.ClassifyHTTPStatusReason(resp.StatusCode)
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
		Stream:        true,
		Status:        resp.StatusCode,
		Reason:        reason,
		RuntimeState:  runtimeState,
		Duration:      now.Sub(startedAt),
		LeaseDuration: leaseDurationSince(lease, now),
	})
	if resp.StatusCode >= http.StatusInternalServerError {
		s.logger.Error("upstream returned 5xx response",
			"user", cl.userName,
			"client", cl.id,
			"model", model,
			"endpoint", string(spec.Endpoint),
			"status", resp.StatusCode,
		)
	}
	writeCommittedError(w, r, resp.StatusCode, reason,
		fmt.Sprintf("upstream returned status %d", resp.StatusCode))
}

func classifyReadError(
	r *http.Request,
	readErr error,
	logger *slog.Logger,
	cl clientEntry,
	model string,
	endpoint usage.Endpoint,
) (int, string, string, bool) {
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
		reason = "request_canceled"
		msg = "an admin canceled the request"
	default:
		logger.Error("failed reading upstream response body",
			"user", cl.userName,
			"client", cl.id,
			"model", model,
			"endpoint", string(endpoint),
			"error", readErr,
		)
	}

	return status, reason, msg, writeResp
}

func relayUncommittedHeaders(w http.ResponseWriter, resp *http.Response, concLimit, concAvail int) {
	copySelectedHeaders(w.Header(), resp.Header, responseHeaders)
	writeRateLimitHeaders(w, concLimit, concAvail)
	w.WriteHeader(resp.StatusCode)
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
	committed bool,
) {
	endpoint := spec.Endpoint
	defer func() { _ = resp.Body.Close() }()

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	isSSE := strings.Contains(ct, "text/event-stream")

	if committed && resp.StatusCode >= http.StatusBadRequest {
		s.relayCommittedUpstreamError(w, r, resp, target, cl, listener, spec, model, runtimeState, lease, startedAt)

		return
	}

	if isSSE {
		if !committed {
			relayUncommittedHeaders(w, resp, concLimit, concAvail)
		}
		s.relaySSE(w, r, resp, target, cl, listener, spec, model, runtimeState, lease, startedAt, committed)

		return
	}

	if !strings.Contains(ct, "json") {
		if !committed {
			relayUncommittedHeaders(w, resp, concLimit, concAvail)
		}
		s.relayPassthrough(w, r, resp, target, cl, listener, spec, model, runtimeState, lease, startedAt, committed)

		return
	}

	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, s.cfg.MaxBodyBytes+1))
	if readErr != nil {
		status, reason, msg, writeResp := classifyReadError(r, readErr, s.logger, cl, model, endpoint)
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
			Stream:        committed,
			Status:        status,
			Reason:        reason,
			RuntimeState:  runtimeState,
			Duration:      dur,
			LeaseDuration: leaseDur,
		})
		if writeResp {
			if committed {
				writeCommittedError(w, r, status, reason, msg)
			} else {
				writeError(w, r, status, reason, msg, reason == "request_canceled")
			}
		}

		return
	}

	if int64(len(respBody)) > s.cfg.MaxBodyBytes {
		s.logger.Error("upstream response body exceeded max_body_bytes",
			"user", cl.userName,
			"client", cl.id,
			"model", model,
			"endpoint", string(endpoint),
			"limit", s.cfg.MaxBodyBytes,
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
			Stream:        committed,
			Status:        http.StatusBadGateway,
			Reason:        "upstream_response_too_large",
			RuntimeState:  runtimeState,
			Duration:      dur,
			LeaseDuration: leaseDur,
		})
		if committed {
			writeCommittedError(
				w,
				r,
				http.StatusBadGateway,
				"upstream_response_too_large",
				"upstream response too large",
			)
		} else {
			writeError(w, r, http.StatusBadGateway, "upstream_response_too_large", "upstream response too large", false)
		}

		return
	}

	// OpenRouter can fail after it has sent the status.
	failedLate := resp.StatusCode == http.StatusOK && usage.HasError(respBody)
	if committed && failedLate {
		s.recordCommittedFailedLate(
			w, r, cl, target, listener, spec, model, runtimeState, lease, startedAt, endpoint, respBody,
		)

		return
	}
	respBody = scrubFailedLateBody(target, resp, failedLate, respBody)
	if !committed {
		relayBufferedHeaders(w, resp, concLimit, concAvail)
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(target.cfg.StreamWriteTimeout))
	_, _ = w.Write(respBody)

	status := resp.StatusCode
	sum := usage.ParseJSONUsage(endpoint, respBody)
	now := time.Now()
	dur := now.Sub(startedAt)
	durSec := dur.Seconds()
	leaseDur := leaseDurationSince(lease, now)
	recReason := ""
	if failedLate {
		status = http.StatusBadGateway
	}
	if status >= http.StatusBadRequest {
		recReason = activity.ClassifyHTTPStatusReason(status)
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
		Stream:          committed,
		Status:          status,
		Reason:          recReason,
		RuntimeState:    runtimeState,
		Duration:        dur,
		LeaseDuration:   leaseDur,
		HasUsage:        sum.HasUsage,
		InputTokens:     sum.InputTokens,
		CacheReadTokens: sum.CacheReadTokens,
		OutputTokens:    sum.OutputTokens,
	})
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

// scrubFailedLateBody removes account identifiers from a buffered
// upstream body when the upstream has an account.
func scrubFailedLateBody(target *upstreamTarget, resp *http.Response, failedLate bool, respBody []byte) []byte {
	if target.hasAccount() && (failedLate || resp.StatusCode >= http.StatusBadRequest) {
		return withoutAccountID(respBody)
	}
	return respBody
}

// relayBufferedHeaders copies headers for a buffered (non-streaming)
// upstream response and commits its status.
func relayBufferedHeaders(w http.ResponseWriter, resp *http.Response, concLimit, concAvail int) {
	copySelectedHeaders(w.Header(), resp.Header, responseHeaders)
	w.Header().Del("Content-Length")
	writeRateLimitHeaders(w, concLimit, concAvail)
	w.WriteHeader(resp.StatusCode)
}

// logLevel is lower for token counts, because clients send many of them at once.
func logLevel(endpoint usage.Endpoint) slog.Level {
	if endpoint == usage.EndpointCountTokens {
		return slog.LevelDebug
	}

	return slog.LevelInfo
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
	case code == "pool_busy":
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
		if code == "pool_busy" {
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
	committed bool,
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
			_ = rc.SetWriteDeadline(time.Now().Add(target.cfg.StreamWriteTimeout))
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
	if errReason == "" && status >= http.StatusBadRequest {
		errReason = activity.ClassifyHTTPStatusReason(status)
	}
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
		Stream:        committed,
		Status:        status,
		Reason:        errReason,
		RuntimeState:  runtimeState,
		Duration:      now.Sub(startedAt),
		LeaseDuration: leaseDurationSince(lease, now),
	})
	if upstreamErr != nil {
		if committed {
			writeCommittedUpstreamReadError(w, r, status, errReason)

			return
		}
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
	committed bool,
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
			_ = rc.SetWriteDeadline(time.Now().Add(target.cfg.StreamWriteTimeout))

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
	})
	if upstreamErr != nil {
		if committed {
			writeCommittedUpstreamReadError(w, r, status, errReason)

			return
		}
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

// recordCommittedFailedLate records a late upstream HTTP-200 JSON error
// and reports it as an SSE error event on an already committed 200.
func (s *Server) recordCommittedFailedLate(
	w http.ResponseWriter, r *http.Request, cl clientEntry, target *upstreamTarget,
	listener activity.Listener, spec routeSpec, model, runtimeState string,
	lease *policy.Lease, startedAt time.Time, endpoint usage.Endpoint, respBody []byte,
) {
	sum := usage.ParseJSONUsage(endpoint, respBody)
	now := time.Now()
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
		Status:          http.StatusBadGateway,
		Reason:          activity.ClassifyHTTPStatusReason(http.StatusBadGateway),
		RuntimeState:    runtimeState,
		Duration:        now.Sub(startedAt),
		LeaseDuration:   leaseDurationSince(lease, now),
		HasUsage:        sum.HasUsage,
		InputTokens:     sum.InputTokens,
		CacheReadTokens: sum.CacheReadTokens,
		OutputTokens:    sum.OutputTokens,
	})
	writeCommittedError(w, r, http.StatusBadGateway,
		activity.ClassifyHTTPStatusReason(http.StatusBadGateway), "upstream reported an error")
}

// writeCommittedUpstreamReadError reports an interrupted upstream body
// as an SSE error event on an already committed 200. A client cancel
// (499) writes nothing, as with the other committed error paths.
func writeCommittedUpstreamReadError(w http.ResponseWriter, r *http.Request, status int, reason string) {
	if status == 499 {
		return
	}
	msg := "failed reading upstream response"
	switch reason {
	case "request_canceled":
		msg = "an admin canceled the request"
	case "stream_interrupted":
		msg = "upstream stream interrupted"
	}
	writeCommittedError(w, r, status, reason, msg)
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
			return http.StatusServiceUnavailable, "request_canceled"
		}

		return http.StatusBadGateway, "stream_interrupted"
	}

	return respStatus, ""
}
