package proxy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
)

func setupProxy(t *testing.T, upstream http.Handler) (*proxy.Server, *policy.Engine) {
	t.Helper()

	upSrv := httptest.NewServer(upstream)
	t.Cleanup(upSrv.Close)

	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: upSrv.URL, APIKey: "upstream-secret"})
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "sk-alice"},
		"bob_cli":   {User: "bob", Key: "sk-bob"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})

	actStore := activity.NewStore(100, time.Now)
	col := metrics.New(eng, prometheus.NewRegistry())
	srv, err := proxy.New(cfg, eng, col, actStore, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	return srv, eng
}

func TestProxyAllowlistAuthModelsAndStreaming(t *testing.T) {
	up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer upstream-secret", r.Header.Get("Authorization"))

		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"m1"},{"id":"m2"}]}`))
		case "/v1/chat/completions":
			body, _ := io.ReadAll(r.Body)
			assert.Contains(t, string(body), `"stream_options":{"include_usage":true}`)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"))
			_, _ = w.Write(
				[]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":5}}\n\n"),
			)
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	srv, eng := setupProxy(t, up)
	h := srv.Handler()

	// Disallowed route returns 404.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/models/m1/unload", nil))
	require.Equal(t, http.StatusNotFound, rec.Code)

	// Missing auth returns 401.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil))
	require.Equal(t, http.StatusUnauthorized, rec.Code)

	// Refresh models + enable m1 only for members.
	require.NoError(t, srv.RefreshModels(t.Context()))
	require.Equal(t, []string{"mac/m1", "mac/m2"}, eng.Snapshot().DiscoveredModels)
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))

	// Member sees only m1 on GET /v1/models.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/openai/v1/models", nil)
	req.Header.Set("Authorization", "Bearer sk-bob")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"m1"`)
	require.NotContains(t, rec.Body.String(), `"m2"`)

	// For a member, the disabled m2 does not exist.
	req = httptest.NewRequestWithContext(t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m2","stream":true}`),
	)
	req.Header.Set("Authorization", "Bearer sk-bob")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNotFound, rec.Code)

	// Admin streams m2 successfully.
	req = httptest.NewRequestWithContext(t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m2","stream":true}`),
	)
	req.Header.Set("X-Api-Key", "sk-alice")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	// Member gets 503 with x-should-retry: false while the admin has exclusive access.
	require.NoError(t, eng.SetAccessLevel("mac", "alice", policy.AccessLevelExclusive, 0))
	req = httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m1"}`),
	)
	req.Header.Set("Authorization", "Bearer sk-bob")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Equal(t, "false", rec.Header().Get("X-Should-Retry"))
}

func TestRequestRejectedForMemoryRunsAgainAlone(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		status   int
		body     string
		attempts int32
	}{
		{"model does not fit", http.StatusInsufficientStorage, "", 2},
		{
			"conversation does not fit", http.StatusBadRequest,
			`{"error":{"message":"rejected","type":"invalid_request_error","code":"prefill_memory_exceeded"}}`, 2,
		},
		{
			"conversation is too long for the model", http.StatusBadRequest,
			`{"error":{"message":"rejected","type":"invalid_request_error","code":"context_length_exceeded"}}`, 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testRequestRejectedForMemory(t, tc.status, tc.body, tc.attempts)
		})
	}
}

func testRequestRejectedForMemory(t *testing.T, status int, errBody string, wantAttempts int32) {
	t.Helper()

	var attempts atomic.Int32
	bobStarted := make(chan struct{})
	releaseBob := make(chan struct{})

	up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"m1"`)) {
			close(bobStarted)
			<-releaseBob
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"usage":{"prompt_tokens":10,"completion_tokens":2}}`))

			return
		}

		if attempts.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(errBody))

			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"usage":{"prompt_tokens":20,"completion_tokens":5}}`))
	})

	srv, eng := setupProxy(t, up)
	eng.UpdateDiscoveredModels([]string{"mac/m1", "mac/m2"})
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))
	// With top access, Alice does not have to wait until the short pause after Bob's request is over.
	require.NoError(t, eng.SetAccessLevel("mac", "alice", policy.AccessLevelTop, 0))
	h := srv.Handler()

	// Start Bob's active request.
	bobDone := make(chan struct{})
	go func() {
		defer close(bobDone)
		req := httptest.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			"/v1/chat/completions",
			strings.NewReader(`{"model":"m1"}`),
		)
		req.Header.Set("Authorization", "Bearer sk-bob")
		h.ServeHTTP(httptest.NewRecorder(), req)
	}()

	<-bobStarted

	// Release Bob shortly after Alice is rejected.
	go func() {
		time.Sleep(50 * time.Millisecond)
		close(releaseBob)
	}()

	req := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m2"}`),
	)
	req.Header.Set("Authorization", "Bearer sk-alice")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	<-bobDone
	require.Equal(t, wantAttempts, attempts.Load())
	if wantAttempts == 1 {
		require.Equal(t, status, rec.Code)
		require.JSONEq(t, errBody, rec.Body.String())

		return
	}
	require.Equal(t, http.StatusOK, rec.Code)
}

func TestSecondMemoryErrorGoesToTheClient(t *testing.T) {
	t.Parallel()

	const errBody = `{"error":{"message":"rejected","code":"prefill_memory_exceeded"}}`
	var attempts atomic.Int32
	srv, eng := setupProxy(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(errBody))
	}))
	eng.UpdateDiscoveredModels([]string{"mac/m1"})

	req := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m1"}`),
	)
	req.Header.Set("Authorization", "Bearer sk-alice")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	require.EqualValues(t, 2, attempts.Load())
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.JSONEq(t, errBody, rec.Body.String())
}

func FuzzProxyHTTP(f *testing.F) {
	f.Add("POST", "/v1/chat/completions", `{"model":"m1","stream":true}`)
	f.Add("POST", "/v1/audio/transcriptions", "not-multipart")
	f.Add("POST", "/v1/audio/speech", `{"model":"m1","input":"hello"}`)
	f.Add("POST", "/v1/rerank", `{"model":"m1","query":"q","documents":["a"]}`)
	f.Add("POST", "/v1/systemone", `{"model":"m1","input":"x"}`)
	f.Add("POST", "/v1/images/generations", `{"model":"m1","prompt":"sun"}`)
	f.Add("POST", "/v1/images/edits", "not-multipart")
	f.Add("GET", "/v1/models", "")
	f.Add("GET", "/v1/kapi/status", "")
	f.Add("GET", "/v1/models/org/m1", "")
	f.Add("POST", "/v1/messages/count_tokens", `{"model":"m1","messages":[]}`)
	f.Add("POST", "/v1/admin/hack", "{}")

	up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	})

	upSrv := httptest.NewServer(up)
	defer upSrv.Close()

	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: upSrv.URL})
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "sk-alice"}}
	eng, _ := policy.New(cfg, "", time.Now)
	col := metrics.New(eng, prometheus.NewRegistry())
	srv, _ := proxy.New(cfg, eng, col, nil, slog.New(slog.DiscardHandler))
	h := srv.Handler()

	f.Fuzz(func(_ *testing.T, method, path, body string) {
		if method == "" || !strings.HasPrefix(path, "/") {
			return
		}

		req, err := http.NewRequestWithContext(
			context.Background(),
			method,
			"http://example.com"+path,
			strings.NewReader(body),
		)
		if err != nil {
			return
		}

		req.Header.Set("Authorization", "Bearer sk-alice")
		h.ServeHTTP(httptest.NewRecorder(), req)
	})
}

type panicWriter struct {
	http.ResponseWriter
}

func (p *panicWriter) Write(_ []byte) (int, error) {
	panic("boom mid-stream")
}

func TestProxyPanicMidStreamReleasesLeaseAndMalformedJSONReturns400(t *testing.T) {
	up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(
			t,
			"gzip",
			r.Header.Get("Accept-Encoding"),
			"Go transport should negotiate gzip transparently, not forward client br",
		)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"))
	})

	srv, eng := setupProxy(t, up)
	h := srv.Handler()

	// Malformed JSON is rejected with 400 before admission.
	badReq := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{not-json`),
	)
	badReq.Header.Set("Authorization", "Bearer sk-alice")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, badReq)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// Missing model is rejected with 400 before admission.
	noModelReq := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"messages":[]}`),
	)
	noModelReq.Header.Set("Authorization", "Bearer sk-alice")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, noModelReq)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// Panic mid-SSE is recovered and must NOT leak the active request lease.
	req := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m1","stream":true}`),
	)
	req.Header.Set("Authorization", "Bearer sk-alice")
	req.Header.Set("Accept-Encoding", "gzip, br")
	h.ServeHTTP(&panicWriter{ResponseWriter: httptest.NewRecorder()}, req)
	require.Empty(t, eng.Snapshot().ActiveRequestList)
}

func TestTrustedHeaderHandlerAndStripping(t *testing.T) {
	var seenTrustedHeader string
	var seenCookie string
	up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenTrustedHeader = r.Header.Get("Tailscale-User-Login")
		seenCookie = r.Header.Get("Cookie")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":3}}`))
	})

	upSrv := httptest.NewServer(up)
	t.Cleanup(upSrv.Close)

	cfg := config.Default()
	cfg.TrustedProxyListen = "127.0.0.1:8081"
	cfg.TrustedHeader = "Tailscale-User-Login"
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: upSrv.URL, APIKey: "upstream-secret"})
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin, Identity: "alice@example.com"},
		"bob":   {Name: "Bob", Role: config.RoleMember, Identity: "bob@example.com"},
	}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "sk-alice"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	col := metrics.New(eng, prometheus.NewRegistry())
	srv, err := proxy.New(cfg, eng, col, nil, logger)
	require.NoError(t, err)

	trustedH := srv.TrustedHeaderHandler()
	keyH := srv.Handler()

	// 1. Identity-only client works with no Authorization header and strips trusted_header + Cookie.
	req := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m1"}`),
	)
	req.Header.Set("Tailscale-User-Login", "  Bob@Example.COM  ")
	req.Header.Set("Cookie", "session=secret")
	rec := httptest.NewRecorder()
	trustedH.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Empty(t, seenTrustedHeader)
	require.Empty(t, seenCookie)

	// 2. Dummy Bearer token is ignored on trusted listener.
	req = httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m1"}`),
	)
	req.Header.Set("Tailscale-User-Login", "bob@example.com")
	req.Header.Set("Authorization", "Bearer dummy-sdk-key")
	rec = httptest.NewRecorder()
	trustedH.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	// 3. Another user's valid API key is ignored on trusted listener (header wins).
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", false))
	req = httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m1"}`),
	)
	req.Header.Set("Tailscale-User-Login", "bob@example.com")
	req.Header.Set("Authorization", "Bearer sk-alice")
	rec = httptest.NewRecorder()
	trustedH.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNotFound, rec.Code, "bob must not inherit alice's admin role via alice's key")

	// 4. Missing, blank, multi-value, and unknown identity headers fail closed with 401 and Warn log,
	// even when a valid API key is also sent, and never log the API key.
	for _, tc := range []struct {
		name   string
		values []string
		apiKey bool
		reason string
	}{
		{name: "missing", values: nil, apiKey: true, reason: "missing_identity_header"},
		{name: "blank", values: []string{"   "}, apiKey: true, reason: "missing_identity_header"},
		{name: "multiple", values: []string{"bob@example.com", "alice@example.com"}, apiKey: true, reason: "multiple_identity_headers"},
		{name: "unknown", values: []string{"mallory@example.com"}, apiKey: false, reason: "unknown_identity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logBuf.Reset()
			r := httptest.NewRequestWithContext(
				t.Context(),
				http.MethodPost,
				"/v1/chat/completions",
				strings.NewReader(`{"model":"m1"}`),
			)
			for _, v := range tc.values {
				r.Header.Add("Tailscale-User-Login", v)
			}
			if tc.apiKey {
				r.Header.Set("Authorization", "Bearer sk-alice")
			} else {
				r.Header.Set("X-Api-Key", "sk-alice")
			}
			w := httptest.NewRecorder()
			trustedH.ServeHTTP(w, r)
			require.Equal(t, http.StatusUnauthorized, w.Code)
			require.Contains(t, logBuf.String(), tc.reason)
			require.NotContains(t, logBuf.String(), "sk-alice")
		})
	}

	// 5. Cross-origin browser POST is rejected with 403 OpenAI error.
	req = httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m1"}`),
	)
	req.Header.Set("Tailscale-User-Login", "alice@example.com")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	trustedH.ServeHTTP(rec, req)
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Contains(t, rec.Body.String(), "cross-origin browser requests are not allowed")

	// 6. Normal key listener ignores Tailscale-User-Login and never matches empty-key clients.
	req = httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m1"}`),
	)
	req.Header.Set("Tailscale-User-Login", "alice@example.com")
	rec = httptest.NewRecorder()
	keyH.ServeHTTP(rec, req)
	require.Equal(t, http.StatusUnauthorized, rec.Code)

	// 7. Normal key listener also strips configured trusted_header and Cookie before calling upstream.
	seenTrustedHeader = "dirty"
	seenCookie = "dirty"
	req = httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m1"}`),
	)
	req.Header.Set("Authorization", "Bearer sk-alice")
	req.Header.Set("Tailscale-User-Login", "spoofed@example.com")
	req.Header.Set("Cookie", "sid=123")
	rec = httptest.NewRecorder()
	keyH.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Empty(t, seenTrustedHeader)
	require.Empty(t, seenCookie)
}

func TestKeyListenerSelfServeStatusEndpoint(t *testing.T) {
	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: "http://127.0.0.1:8000"})
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "sk-alice"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	actStore := activity.NewStore(100, time.Now)
	col := metrics.New(eng, prometheus.NewRegistry())
	srv, err := proxy.New(cfg, eng, col, actStore, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	h := srv.Handler()

	for _, path := range []string{"/v1/kapi/status", "/openai/v1/kapi/status"} {
		// Unauthenticated request returns 401.
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		require.Equal(t, http.StatusUnauthorized, rec.Code, "path %s", path)

		// Authenticated request returns 200 with user status JSON.
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer sk-alice")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, "path %s", path)
		require.Contains(t, rec.Body.String(), `"user":"Alice"`)
		require.Contains(t, rec.Body.String(), `"status":"available"`)
	}
}

func FuzzTrustedHeaderProxyHTTP(f *testing.F) {
	f.Add("POST", "/v1/chat/completions", "alice@example.com", "", "", `{"model":"m1"}`)
	f.Add("POST", "/v1/chat/completions", "alice@example.com", "bob@example.com", "cross-site", `{"model":"m1"}`)
	f.Add("GET", "/v1/models", "unknown@example.com", "", "", "")
	f.Add("GET", "/v1/kapi/status", "alice@example.com", "", "", "")

	up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	})

	upSrv := httptest.NewServer(up)
	defer upSrv.Close()

	cfg := config.Default()
	cfg.TrustedProxyListen = "127.0.0.1:8081"
	cfg.TrustedHeader = "Tailscale-User-Login"
	cfg.TrustedNameHeader = "Tailscale-User-Name"
	cfg.TrustedAutoProvision = config.TrustedAutoProvisionAllow
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: upSrv.URL})
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin, Identity: "alice@example.com"},
	}
	eng, _ := policy.New(cfg, "", time.Now)
	col := metrics.New(eng, prometheus.NewRegistry())
	srv, _ := proxy.New(cfg, eng, col, nil, slog.New(slog.DiscardHandler))
	h := srv.TrustedHeaderHandler()

	f.Fuzz(func(_ *testing.T, method, path, ident1, ident2, secFetchSite, body string) {
		if method == "" || !strings.HasPrefix(path, "/") {
			return
		}

		req, err := http.NewRequestWithContext(
			context.Background(),
			method,
			"http://example.com"+path,
			strings.NewReader(body),
		)
		if err != nil {
			return
		}

		if ident1 != "" {
			req.Header.Add("Tailscale-User-Login", ident1)
		}
		if ident2 != "" {
			req.Header.Add("Tailscale-User-Login", ident2)
		}
		if secFetchSite != "" {
			req.Header.Set("Sec-Fetch-Site", secFetchSite)
		}

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusInternalServerError {
			panic("unexpected 500 in trusted header fuzz")
		}
		if ident1 != "" && ident2 != "" && rec.Code == http.StatusOK && path != "/healthz" {
			panic("duplicate identity header was accepted")
		}
	})
}

func TestProxyConcurrencyCapRateLimitHeadersAndSSEError(t *testing.T) {
	gate := make(chan struct{})
	var closeGateOnce sync.Once
	releaseGate := func() { closeGateOnce.Do(func() { close(gate) }) }
	t.Cleanup(releaseGate)

	var blockedFirst atomic.Bool
	var sseErrorMode atomic.Bool

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
			return
		}
		if r.URL.Path == "/v1/embeddings" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"embedding":[0.1]}],"usage":{"prompt_tokens":2}}`))
			return
		}
		if sseErrorMode.Load() {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(
				[]byte(
					"data: {\"error\":{\"message\":\"Scheduler waiting queue full: 32 >= 32\",\"type\":\"server_error\"}}\n\ndata: [DONE]\n\n",
				),
			)
			return
		}
		if blockedFirst.CompareAndSwap(false, true) {
			<-gate
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(
			[]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`),
		)
	}))
	defer up.Close()

	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: up.URL})
	cfg.Pools = map[string]config.PoolConfig{"mac": {MaxConcurrentRequests: 1, QueueTimeout: new(time.Duration)}}
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "sk-alice"},
		"bob_cli":   {User: "bob", Key: "sk-bob"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))

	actStore := activity.NewStore(100, time.Now)
	col := metrics.New(eng, prometheus.NewRegistry())
	srv, err := proxy.New(cfg, eng, col, actStore, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	h := srv.Handler()

	// Hold the single concurrency slot with an in-flight request.
	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			"/v1/chat/completions",
			strings.NewReader(`{"model":"m1"}`),
		)
		req.Header.Set("Authorization", "Bearer sk-alice")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		firstDone <- rec
	}()

	require.Eventually(t, func() bool {
		return len(eng.Snapshot().ActiveRequests) == 1
	}, 2*time.Second, 10*time.Millisecond)

	// Second request hits the concurrency cap: 503 pool_busy, Retry-After < 60, no X-Should-Retry, RateLimit headers.
	req2 := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m1"}`),
	)
	req2.Header.Set("Authorization", "Bearer sk-bob")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	require.Equal(t, http.StatusServiceUnavailable, rec2.Code)
	require.Empty(t, rec2.Header().Get("X-Should-Retry"))
	require.NotEmpty(t, rec2.Header().Get("Retry-After"))
	require.Equal(t, `"inference";q=1;qu="concurrent-requests"`, rec2.Header().Get("Ratelimit-Policy"))
	require.Equal(t, `"inference";a=0`, rec2.Header().Get("Ratelimit"))
	body2 := rec2.Body.String()
	require.Contains(t, body2, `"type":"server_error"`)
	require.Contains(t, body2, `"code":"pool_busy"`)
	require.NotContains(t, strings.ToLower(body2), "quota")
	require.NotContains(t, strings.ToLower(body2), "budget")

	// Exempt /v1/embeddings succeeds while at cap and omits RateLimit headers.
	reqEmb := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/embeddings",
		strings.NewReader(`{"model":"m1","input":"hi"}`),
	)
	reqEmb.Header.Set("Authorization", "Bearer sk-bob")
	recEmb := httptest.NewRecorder()
	h.ServeHTTP(recEmb, reqEmb)
	require.Equal(t, http.StatusOK, recEmb.Code)
	require.Empty(t, recEmb.Header().Get("Ratelimit-Policy"))
	require.Empty(t, recEmb.Header().Get("Ratelimit"))

	// Release the first request and verify admitted response also carries RateLimit headers.
	releaseGate()
	rec1 := <-firstDone
	require.Equal(t, http.StatusOK, rec1.Code)
	require.Equal(t, `"inference";q=1;qu="concurrent-requests"`, rec1.Header().Get("Ratelimit-Policy"))
	require.Equal(t, `"inference";a=0`, rec1.Header().Get("Ratelimit"))

	// Policy 503 (exclusive access) must still send X-Should-Retry: false and NO Retry-After.
	require.NoError(t, eng.SetAccessLevel("mac", "alice", policy.AccessLevelExclusive, 0))
	reqPol := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m1"}`),
	)
	reqPol.Header.Set("Authorization", "Bearer sk-bob")
	recPol := httptest.NewRecorder()
	h.ServeHTTP(recPol, reqPol)
	require.Equal(t, http.StatusServiceUnavailable, recPol.Code)
	require.Equal(t, "false", recPol.Header().Get("X-Should-Retry"))
	require.Empty(t, recPol.Header().Get("Retry-After"))
	require.Contains(t, recPol.Body.String(), `"type":"access_denied"`)
	require.NoError(t, eng.SetAccessLevel("mac", "alice", policy.AccessLevelNormal, 0))

	// Mid-stream SSE error event is recorded as 502 upstream_stream_error in activity.
	sseErrorMode.Store(true)
	reqSSE := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m1","stream":true}`),
	)
	reqSSE.Header.Set("Authorization", "Bearer sk-alice")
	recSSE := httptest.NewRecorder()
	h.ServeHTTP(recSSE, reqSSE)
	require.Equal(t, http.StatusOK, recSSE.Code)

	recent := actStore.Recent()
	require.NotEmpty(t, recent)
	last := recent[0]
	require.Positive(t, last.ID)
	require.Equal(t, activity.ListenerProxy, last.Listener)
	require.Equal(t, activity.KindChat, last.Kind)
	require.True(t, last.Stream)
	require.Equal(t, http.StatusBadGateway, last.Status)
	require.Equal(t, "upstream_stream_error", last.Reason)
}

func TestProxyRejectsDuplicateAndOversizedModelKeys(t *testing.T) {
	up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"m1"}]}`))
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	exact256 := strings.Repeat("a", 256)
	srv, eng := setupProxy(t, up)
	eng.UpdateDiscoveredModels([]string{"mac/" + exact256})
	h := srv.Handler()

	// Duplicate case-insensitive model keys are rejected with 400.
	dupReq := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"forbidden","Model":"m1"}`),
	)
	dupReq.Header.Set("Authorization", "Bearer sk-bob")
	dupRec := httptest.NewRecorder()
	h.ServeHTTP(dupRec, dupReq)
	require.Equal(t, http.StatusBadRequest, dupRec.Code)
	require.Contains(t, dupRec.Body.String(), `"duplicate model key in request body"`)

	// Model names longer than 256 bytes are rejected with 400.
	tooLong := strings.Repeat("a", 257)
	longReq := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"`+tooLong+`"}`),
	)
	longReq.Header.Set("Authorization", "Bearer sk-bob")
	longRec := httptest.NewRecorder()
	h.ServeHTTP(longRec, longReq)
	require.Equal(t, http.StatusBadRequest, longRec.Code)
	require.Contains(t, longRec.Body.String(), `"invalid_model"`)

	// Model name of exactly 256 bytes is allowed through validation.
	okReq := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"`+exact256+`"}`),
	)
	okReq.Header.Set("Authorization", "Bearer sk-alice")
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okReq)
	require.Equal(t, http.StatusOK, okRec.Code)
}

func TestProxyRejectedAPIKeysAndDisallowedRoutes(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: "http://127.0.0.1:1"})
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "sk-valid"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)

	reg := prometheus.NewRegistry()
	col := metrics.New(eng, reg)

	srv, err := proxy.New(cfg, eng, col, nil, logger)
	require.NoError(t, err)
	h := srv.Handler()

	// Disallowed route produces no log entry at Info level.
	req404 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/nope", nil)
	rec404 := httptest.NewRecorder()
	h.ServeHTTP(rec404, req404)
	require.Equal(t, http.StatusNotFound, rec404.Code)
	require.Empty(t, logBuf.String())

	// Missing API key logs Warn with remote and increments counter.
	reqMissing := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil)
	reqMissing.RemoteAddr = "192.0.2.10:54321"
	recMissing := httptest.NewRecorder()
	h.ServeHTTP(recMissing, reqMissing)
	require.Equal(t, http.StatusUnauthorized, recMissing.Code)

	// Invalid API key logs Warn without leaking the key and increments counter.
	const badKey = "sk-secret-do-not-log"
	reqBad := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil)
	reqBad.RemoteAddr = "192.0.2.11:54322"
	reqBad.Header.Set("Authorization", "Bearer "+badKey)
	recBad := httptest.NewRecorder()
	h.ServeHTTP(recBad, reqBad)
	require.Equal(t, http.StatusUnauthorized, recBad.Code)

	logs := logBuf.String()
	require.Contains(t, logs, `"reason":"missing_api_key"`)
	require.Contains(t, logs, `"remote":"192.0.2.10:54321"`)
	require.Contains(t, logs, `"reason":"invalid_api_key"`)
	require.Contains(t, logs, `"remote":"192.0.2.11:54322"`)
	require.NotContains(t, logs, badKey)

	families, err := reg.Gather()
	require.NoError(t, err)
	counts := map[string]float64{}
	for _, mf := range families {
		if mf.GetName() != "kapi_auth_rejected_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			var listener, reason string
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "listener" {
					listener = lp.GetValue()
				}
				if lp.GetName() == "reason" {
					reason = lp.GetValue()
				}
			}
			counts[listener+"/"+reason] = m.GetCounter().GetValue()
		}
	}
	require.InDelta(t, 1.0, counts["proxy/missing_api_key"], 0)
	require.InDelta(t, 1.0, counts["proxy/invalid_api_key"], 0)
}

func TestProxyBodyReadTimeout(t *testing.T) {
	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: "http://127.0.0.1:1"})
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "sk-alice"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)

	srv, err := proxy.New(cfg, eng, nil, nil, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	srv.SetBodyReadTimeout(80 * time.Millisecond)

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })

	go func() {
		_, _ = pw.Write([]byte(`{"model":"m1"`))
		// Intentionally leave the pipe open so the server hits its body read deadline.
	}()

	req, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		ts.URL+"/v1/chat/completions",
		pr,
	)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer sk-alice")
	req.Header.Set("Content-Type", "application/json")

	resp, err := ts.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusRequestTimeout, resp.StatusCode, string(body))
	require.Contains(t, string(body), `"request_timeout"`)
}

func TestProxyNonLLMRoutesAndModelKinds(t *testing.T) {
	var lastModel atomic.Value
	var lastPath atomic.Value

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPath.Store(r.URL.Path)
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[
				{"id":"chat-m","model_type":"vlm"},
				{"id":"stt-m","model_type":"audio_stt"},
				{"id":"tts-m","model_type":"audio_tts"},
				{"id":"emb-m","model_type":"embedding"},
				{"id":"rr-m","model_type":"reranker"},
				{"id":"dec-m","model_type":"decision"},
				{"id":"img-m","model_type":"image"}
			]}`))
		case "/v1/audio/transcriptions":
			mr, err := r.MultipartReader()
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			for {
				p, err := mr.NextPart()
				if err != nil {
					break
				}
				if p.FormName() == "model" {
					b, _ := io.ReadAll(p)
					lastModel.Store(string(b))
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"text":"hello"}`))
		case "/v1/audio/speech":
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write([]byte{0x49, 0x44, 0x33, 0x04})
		case "/v1/rerank":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[{"index":0,"relevance_score":0.99}],"usage":{"total_tokens":42}}`))
		case "/v1/systemone":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"decision":"yes","usage":{"input_tokens":19,"output_tokens":0}}`))
		case "/v1/images/generations":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"b64_json":"aGVsbG8="}]}`))
		case "/v1/images/edits":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"b64_json":"ZWRpdA=="}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(up.Close)

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: up.URL})
	cfg.StripModelPrefixes = []string{"local/"}
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "sk-alice"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	actStore := activity.NewStore(50, time.Now)
	srv, err := proxy.New(cfg, eng, nil, actStore, logger)
	require.NoError(t, err)

	require.NoError(t, srv.RefreshModels(t.Context()))

	snap := eng.Snapshot()
	require.Equal(t, "chat", snap.ModelKinds["mac/chat-m"])
	require.Equal(t, "audio", snap.ModelKinds["mac/stt-m"])
	require.Equal(t, "audio", snap.ModelKinds["mac/tts-m"])
	require.Equal(t, "embedding", snap.ModelKinds["mac/emb-m"])
	require.Equal(t, "rerank", snap.ModelKinds["mac/rr-m"])
	require.Equal(t, "decision", snap.ModelKinds["mac/dec-m"])
	require.Equal(t, "image", snap.ModelKinds["mac/img-m"])

	h := srv.Handler()

	// Multipart STT with prefix strip.
	var sttBuf bytes.Buffer
	sttW := multipart.NewWriter(&sttBuf)
	require.NoError(t, sttW.WriteField("model", "local/stt-m"))
	fw, err := sttW.CreateFormFile("file", "a.wav")
	require.NoError(t, err)
	_, err = fw.Write([]byte("audio"))
	require.NoError(t, err)
	require.NoError(t, sttW.Close())

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/audio/transcriptions", &sttBuf)
	req.Header.Set("Authorization", "Bearer sk-alice")
	req.Header.Set("Content-Type", sttW.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "stt-m", lastModel.Load())

	// Duplicate model in multipart images/edits is rejected with 400.
	var dupBuf bytes.Buffer
	dupW := multipart.NewWriter(&dupBuf)
	require.NoError(t, dupW.WriteField("model", "img-m"))
	require.NoError(t, dupW.WriteField("Model", "other"))
	require.NoError(t, dupW.Close())
	dupReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/images/edits", &dupBuf)
	dupReq.Header.Set("Authorization", "Bearer sk-alice")
	dupReq.Header.Set("Content-Type", dupW.FormDataContentType())
	dupRec := httptest.NewRecorder()
	h.ServeHTTP(dupRec, dupReq)
	require.Equal(t, http.StatusBadRequest, dupRec.Code)

	// Binary TTS response.
	ttsReq := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/v1/audio/speech", strings.NewReader(`{"model":"tts-m","input":"hi"}`),
	)
	ttsReq.Header.Set("Authorization", "Bearer sk-alice")
	ttsRec := httptest.NewRecorder()
	h.ServeHTTP(ttsRec, ttsReq)
	require.Equal(t, http.StatusOK, ttsRec.Code)
	require.Equal(t, "audio/mpeg", ttsRec.Header().Get("Content-Type"))
	require.Equal(t, []byte{0x49, 0x44, 0x33, 0x04}, ttsRec.Body.Bytes())

	// Rerank, decision, and image generation.
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/v1/rerank", `{"model":"rr-m","query":"q","documents":["a"]}`},
		{"/v1/systemone", `{"model":"dec-m","input":"x"}`},
		{"/v1/images/generations", `{"model":"img-m","prompt":"cat"}`},
	} {
		r2 := httptest.NewRequestWithContext(t.Context(), http.MethodPost, tc.path, strings.NewReader(tc.body))
		r2.Header.Set("Authorization", "Bearer sk-alice")
		w2 := httptest.NewRecorder()
		h.ServeHTTP(w2, r2)
		require.Equal(t, http.StatusOK, w2.Code, "%s: %s", tc.path, w2.Body.String())
	}

	// Non-token endpoints (audio/image) must not emit zero-token warnings.
	require.NotContains(t, logBuf.String(), "zero tokens")

	// Activity kinds and systemone/rerank usage are recorded properly.
	events := actStore.Recent()
	byEndpoint := map[string]activity.Record{}
	for _, ev := range events {
		byEndpoint[ev.Endpoint] = ev
	}
	require.Equal(t, activity.KindAudio, byEndpoint["/v1/audio/transcriptions"].Kind)
	require.Equal(t, activity.KindAudio, byEndpoint["/v1/audio/speech"].Kind)
	require.Equal(t, activity.KindRerank, byEndpoint["/v1/rerank"].Kind)
	require.Equal(t, int64(42), byEndpoint["/v1/rerank"].InputTokens)
	require.Equal(t, activity.KindDecision, byEndpoint["/v1/systemone"].Kind)
	require.Equal(t, int64(19), byEndpoint["/v1/systemone"].InputTokens)
	require.Equal(t, int64(0), byEndpoint["/v1/systemone"].OutputTokens)
	require.Equal(t, activity.KindImage, byEndpoint["/v1/images/generations"].Kind)
}

func TestProxyMultiUpstreamRoutingAndPartialOutage(t *testing.T) {
	var chatAuth atomic.Value
	var imgAuth atomic.Value
	var imgDown atomic.Bool
	var chatImgHits atomic.Int64

	chatUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chatAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"chat-1","model_type":"vlm"}]}`))
			return
		}
		if r.URL.Path == "/v1/images/generations" {
			chatImgHits.Add(1)
			http.Error(w, "wrong upstream", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":3}}`))
	}))
	t.Cleanup(chatUp.Close)

	imgUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if imgDown.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		imgAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"img-1"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"aGVsbG8="}]}`))
	}))
	t.Cleanup(imgUp.Close)

	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{
		"llm": {Type: "omlx", URL: chatUp.URL, APIKey: "sk-chat-up"}, //nolint:gosec // test fixture key
		"images": { //nolint:gosec // test fixture key
			URL:              imgUp.URL,
			APIKey:           "sk-img-up",
			DefaultModelKind: "image",
		},
	}
	cfg.DefaultUpstreams = []string{"llm", "images"}
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "sk-alice"},
		"bob_cli":   {User: "bob", Key: "sk-bob"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	actStore := activity.NewStore(50, time.Now)
	t.Cleanup(func() { _ = actStore.Close() })
	srv, err := proxy.New(cfg, eng, nil, actStore, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	require.NoError(t, srv.RefreshModels(t.Context()))
	require.Equal(t, "Bearer sk-chat-up", chatAuth.Load())

	snap := eng.Snapshot()
	require.Equal(t, []string{"images/img-1", "llm/chat-1"}, snap.DiscoveredModels)
	require.Equal(t, "image", snap.ModelKinds["images/img-1"])
	require.Len(t, snap.Upstreams, 2)

	h := srv.Handler()

	// Merged /v1/models returns both models for admin.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer sk-alice")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"chat-1"`)
	require.Contains(t, rec.Body.String(), `"img-1"`)

	// Image generation routes to the image upstream with its own bearer key.
	imgReq := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"img-1","prompt":"sun"}`),
	)
	imgReq.Header.Set("Authorization", "Bearer sk-alice")
	imgRec := httptest.NewRecorder()
	h.ServeHTTP(imgRec, imgReq)
	require.Equal(t, http.StatusOK, imgRec.Code, imgRec.Body.String())
	require.Equal(t, "Bearer sk-img-up", imgAuth.Load())

	// Exclusive access of Alice blocks Bob's image generation even if img-1 is enabled for members.
	require.NoError(t, eng.SetModelMemberEnabled("images/img-1", true))
	require.NoError(t, eng.SetAccessLevel("images", "alice", policy.AccessLevelExclusive, 0))
	bobImgReq := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"img-1","prompt":"moon"}`),
	)
	bobImgReq.Header.Set("Authorization", "Bearer sk-bob")
	bobImgRec := httptest.NewRecorder()
	h.ServeHTTP(bobImgRec, bobImgReq)
	require.Equal(t, http.StatusServiceUnavailable, bobImgRec.Code)
	require.NoError(t, eng.SetAccessLevel("images", "alice", policy.AccessLevelNormal, 0))

	// Partial outage: when image upstream is down, refresh updates health while /v1/models still
	// returns 200 with chat-1, and img-1 routes are preserved so image requests never misroute to chat.
	imgDown.Store(true)
	require.Error(t, srv.RefreshModels(t.Context()))
	req2 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil)
	req2.Header.Set("Authorization", "Bearer sk-alice")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	require.Equal(t, http.StatusOK, rec2.Code)
	require.Contains(t, rec2.Body.String(), `"chat-1"`)
	require.False(t, eng.Snapshot().Upstreams[0].Healthy)

	imgAfterOutage := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"img-1","prompt":"star"}`),
	)
	imgAfterOutage.Header.Set("Authorization", "Bearer sk-alice")
	imgAfterRec := httptest.NewRecorder()
	h.ServeHTTP(imgAfterRec, imgAfterOutage)
	require.Equal(t, http.StatusServiceUnavailable, imgAfterRec.Code)
	require.Zero(t, chatImgHits.Load(), "image request must not fall back to chat upstream")

	// An unknown model is not sent to any upstream.
	unknownReq := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"nonexistent","messages":[]}`),
	)
	unknownReq.Header.Set("Authorization", "Bearer sk-alice")
	unknownRec := httptest.NewRecorder()
	h.ServeHTTP(unknownRec, unknownReq)
	require.Equal(t, http.StatusNotFound, unknownRec.Code)
	require.Contains(t, unknownRec.Body.String(), "model_not_found")

	events := actStore.Recent()
	foundImgUpstream := false
	for _, ev := range events {
		if ev.Endpoint == "/v1/images/generations" && ev.Upstream == "images" {
			foundImgUpstream = true
		}
	}
	require.True(t, foundImgUpstream)
}

func TestProxyBudgetExceeded429(t *testing.T) {
	t.Parallel()

	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"m1","model_type":"llm"}]}`))

			return
		}
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"content":"hi"}}]}`))
	}))
	t.Cleanup(upSrv.Close)

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: upSrv.URL})
	cfg.Policy.Budgets = map[string]config.BudgetConfig{
		"session": {Window: 10 * time.Minute, MaxActiveTime: 30 * time.Second},
	}
	cfg.Users = map[string]config.UserConfig{
		"bob": {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"bob_cli": {User: "bob", Key: "sk-bob"},
	}

	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))
	eng.RecordBudgetUsage("bob", now.Add(-2*time.Minute), 40*time.Second)

	actStore := activity.NewStore(100, func() time.Time { return now })
	t.Cleanup(func() { _ = actStore.Close() })
	col := metrics.New(eng, prometheus.NewRegistry())
	srv, err := proxy.New(cfg, eng, col, actStore, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	h := srv.Handler()

	req := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m1","messages":[{"role":"user","content":"hi"}]}`),
	)
	req.Header.Set("Authorization", "Bearer sk-bob")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Equal(t, "false", rec.Header().Get("X-Should-Retry"))
	require.Empty(t, rec.Header().Get("Retry-After"))
	require.Contains(t, rec.Body.String(), `"type":"rate_limit_error"`)
	require.Contains(t, rec.Body.String(), `"code":"budget_exceeded"`)
}

func TestExclusiveDenialRecordsReasonDetail(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(
			[]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`),
		)
	}))
	t.Cleanup(up.Close)

	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: up.URL})
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "sk-alice"},
		"bob_cli":   {User: "bob", Key: "sk-bob"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})
	store := activity.NewStore(100, time.Now)
	t.Cleanup(func() { _ = store.Close() })
	col := metrics.New(eng, prometheus.NewRegistry())
	srv, err := proxy.New(cfg, eng, col, store, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	h := srv.Handler()

	require.NoError(t, eng.SetAccessLevel("mac", "alice", policy.AccessLevelExclusive, 0))

	reqBob := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m1","stream":true}`),
	)
	reqBob.Header.Set("Authorization", "Bearer sk-bob")
	recBob := httptest.NewRecorder()
	h.ServeHTTP(recBob, reqBob)
	require.Equal(t, http.StatusServiceUnavailable, recBob.Code)
	require.NotContains(t, recBob.Body.String(), "Alice")

	store.Flush()
	recent := store.Recent()
	require.NotEmpty(t, recent)
	require.Equal(t, "exclusive", recent[0].Reason)
	require.Contains(t, recent[0].ReasonDetail, "Alice")
	require.True(t, recent[0].Stream)
}

func TestDisconnectBeforeTheRetry(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	ctx, disconnect := context.WithCancel(t.Context())
	srv, eng := setupProxy(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInsufficientStorage)
		time.AfterFunc(50*time.Millisecond, disconnect)
	}))
	eng.UpdateDiscoveredModels([]string{"mac/m1"})
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))

	req := httptest.NewRequestWithContext(
		ctx,
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m1"}`),
	)
	req.Header.Set("Authorization", "Bearer sk-bob")
	srv.Handler().ServeHTTP(httptest.NewRecorder(), req)
	require.EqualValues(t, 1, calls.Load(), "the upstream does not get a request which nobody waits for")
	require.Empty(t, eng.Snapshot().ActiveRequestList)
}

func TestProxyJSONErrorReasonAndCancelWhileReadingBody(t *testing.T) {
	t.Parallel()

	hdrSent := make(chan struct{})
	releaseBody := make(chan struct{})
	var holdBody atomic.Bool

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !holdBody.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		_, _ = w.Write([]byte(`{"partial":`))
		if fl != nil {
			fl.Flush()
		}
		close(hdrSent)
		<-releaseBody
	}))
	t.Cleanup(up.Close)

	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: up.URL})
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{
		"bob": {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"bob_cli": {User: "bob", Key: "sk-bob"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})
	store := activity.NewStore(100, time.Now)
	t.Cleanup(func() { _ = store.Close() })
	col := metrics.New(eng, prometheus.NewRegistry())
	srv, err := proxy.New(cfg, eng, col, store, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	h := srv.Handler()

	// Upstream 500 JSON response persists reason "upstream_error" so Activity drill-down matches.
	req500 := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m1"}`),
	)
	req500.Header.Set("Authorization", "Bearer sk-bob")
	rec500 := httptest.NewRecorder()
	h.ServeHTTP(rec500, req500)
	require.Equal(t, http.StatusInternalServerError, rec500.Code)

	store.Flush()
	page := store.Query(activity.Query{Reason: "upstream_error", Limit: 10})
	require.Len(t, page.Events, 1)
	require.Equal(t, http.StatusInternalServerError, page.Events[0].Status)
	require.Equal(t, "upstream_error", page.Events[0].Reason)

	// Canceling while reading an open JSON response body records 503 request_canceled, not 502 upstream_error.
	holdBody.Store(true)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reqHold := httptest.NewRequestWithContext(
			context.Background(),
			http.MethodPost,
			"/v1/chat/completions",
			strings.NewReader(`{"model":"m1"}`),
		)
		reqHold.Header.Set("Authorization", "Bearer sk-bob")
		recHold := httptest.NewRecorder()
		h.ServeHTTP(recHold, reqHold)
		done <- recHold
	}()

	<-hdrSent
	snap := eng.Snapshot()
	require.Len(t, snap.ActiveRequestList, 1)
	require.True(t, eng.CancelUserRequest("bob", snap.ActiveRequestList[0].ID))

	recHold := <-done
	close(releaseBody)
	require.Equal(t, http.StatusServiceUnavailable, recHold.Code)

	store.Flush()
	recent := store.Recent()
	require.NotEmpty(t, recent)
	require.Equal(t, http.StatusServiceUnavailable, recent[0].Status)
	require.Equal(t, "request_canceled", recent[0].Reason)
}

func TestUpstream5xxDoesNotLogResponseBody(t *testing.T) {
	const canary = "CANARY_SECRET_RESPONSE_BODY_991122"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"` + canary + `"}`))
	}))
	defer up.Close()

	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: up.URL})
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"a": {User: "alice", Key: "sk-alice"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	srv, err := proxy.New(cfg, eng, nil, nil, logger)
	require.NoError(t, err)

	req := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/chat/completions",
		strings.NewReader(`{"model":"m1","messages":[]}`),
	)
	req.Header.Set("Authorization", "Bearer sk-alice")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.NotContains(t, logBuf.String(), canary)
	require.NotContains(t, logBuf.String(), "body_snippet")
}

func TestModelsServedFromCacheWithLiveFallback(t *testing.T) {
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"m1","object":"model","custom_field":"keep"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer up.Close()

	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: up.URL})
	cfg.Policy.DefaultMemberAccess = config.MemberAccessDeny
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "sk-alice"},
		"bob_cli":   {User: "bob", Key: "sk-bob"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	srv, err := proxy.New(cfg, eng, nil, nil, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	h := srv.Handler()

	// Cold cache falls back to one live upstream probe.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer sk-alice")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"custom_field":"keep"`)
	require.Equal(t, int32(1), hits.Load())

	// Subsequent GET /v1/models requests serve from cache without probing upstream.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil)
	req2.Header.Set("Authorization", "Bearer sk-bob")
	h.ServeHTTP(rec2, req2)
	require.Equal(t, http.StatusOK, rec2.Code)
	require.NotContains(t, rec2.Body.String(), `"m1"`)
	require.Equal(t, int32(1), hits.Load())

	// Live member access changes take effect immediately against the cached catalog.
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))
	rec3 := httptest.NewRecorder()
	req3 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil)
	req3.Header.Set("Authorization", "Bearer sk-bob")
	h.ServeHTTP(rec3, req3)
	require.Equal(t, http.StatusOK, rec3.Code)
	require.Contains(t, rec3.Body.String(), `"m1"`)
	require.Equal(t, int32(1), hits.Load())
}

func TestProxyModelsFilterByClientModelKinds(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"object":"list","data":[
				{"id":"chat-model","object":"model","model_type":"llm"},
				{"id":"unknown-model","object":"model"},
				{"id":"embed-model","object":"model","model_type":"embedding"},
				{"id":"tts-model","object":"model","model_type":"audio_tts"},
				{"id":"overridden-embed","object":"model","model_type":"llm"}
			]}`))
		case "/v1/embeddings":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}]}`))
		case "/v1/audio/speech":
			_, _ = w.Write([]byte("audio-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()

	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: up.URL})
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Policy.MaxUserAPIKeys = 2
	cfg.Clients = map[string]config.ClientConfig{
		"alice_chat": {User: "alice", Key: "sk-alice-chat", ModelKinds: []string{"chat"}},
		"alice_all":  {User: "alice", Key: "sk-alice-all"},
		"bob_chat":   {User: "bob", Key: "sk-bob-chat", ModelKinds: []string{"chat"}},
		"bob_all":    {User: "bob", Key: "sk-bob-all"},
		"bob_image":  {User: "bob", Key: "sk-bob-image", ModelKinds: []string{"image"}},
	}
	cfg.Models = map[string]config.ModelConfig{
		"mac/overridden-embed": {Kind: string(config.ModelKindEmbedding)},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)

	_, rawKey, err := eng.CreateUserAPIKey("bob", "runtime")
	require.NoError(t, err)

	srv, err := proxy.New(cfg, eng, nil, nil, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.NoError(t, srv.RefreshModels(t.Context()))
	require.NoError(t, eng.SetModelMemberEnabled("mac/unknown-model", false))
	h := srv.Handler()

	listIDs := func(path, key string) []string {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)

		var resp struct {
			Object string `json:"object"`
			Data   []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Equal(t, "list", resp.Object)
		require.NotNil(t, resp.Data)

		ids := make([]string, 0, len(resp.Data))
		for _, item := range resp.Data {
			ids = append(ids, item.ID)
		}
		return ids
	}

	// Admin [chat] client filters kinds, keeps unknown-kind model as chat, respects config override.
	require.ElementsMatch(t, []string{"chat-model", "unknown-model"}, listIDs("/v1/models", "sk-alice-chat"))
	// Unfiltered admin client sees all models.
	require.ElementsMatch(
		t,
		[]string{"chat-model", "unknown-model", "embed-model", "tts-model", "overridden-embed"},
		listIDs("/v1/models", "sk-alice-all"),
	)
	// Member disabled-model filter runs before model_kinds filter.
	require.ElementsMatch(t, []string{"chat-model"}, listIDs("/v1/models", "sk-bob-chat"))
	require.ElementsMatch(t, []string{"chat-model"}, listIDs("/openai/v1/models", "sk-bob-chat"))
	// Unfiltered static member client still only drops disabled model.
	require.ElementsMatch(
		t,
		[]string{"chat-model", "embed-model", "tts-model", "overridden-embed"},
		listIDs("/v1/models", "sk-bob-all"),
	)
	// Runtime portal client stays unfiltered.
	require.ElementsMatch(
		t,
		[]string{"chat-model", "embed-model", "tts-model", "overridden-embed"},
		listIDs("/v1/models", rawKey),
	)
	// All-filtered returns empty JSON list.
	require.Empty(t, listIDs("/v1/models", "sk-bob-image"))

	// Inference requests remain unaffected for filtered clients.
	embReq := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/embeddings",
		strings.NewReader(`{"model":"embed-model","input":"hi"}`),
	)
	embReq.Header.Set("Authorization", "Bearer sk-bob-chat")
	embReq.Header.Set("Content-Type", "application/json")
	embRec := httptest.NewRecorder()
	h.ServeHTTP(embRec, embReq)
	require.Equal(t, http.StatusOK, embRec.Code)

	ttsReq := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/v1/audio/speech",
		strings.NewReader(`{"model":"tts-model","input":"hi"}`),
	)
	ttsReq.Header.Set("Authorization", "Bearer sk-bob-chat")
	ttsReq.Header.Set("Content-Type", "application/json")
	ttsRec := httptest.NewRecorder()
	h.ServeHTTP(ttsRec, ttsReq)
	require.Equal(t, http.StatusOK, ttsRec.Code)
}

func TestQueueProxyTTFTExcludesWaitAndCancelNotBilled(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var reqNum atomic.Int32

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"m1","object":"model"}]}`))
			return
		}
		n := reqNum.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		if n == 1 {
			close(firstStarted)
			<-releaseFirst
		}
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer up.Close()

	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: up.URL})
	cfg.Pools = map[string]config.PoolConfig{"mac": {MaxConcurrentRequests: 1, QueueTimeout: new(5 * time.Second)}}
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleMember},
		"bob":   {Name: "Bob", Role: config.RoleMember},
		"carol": {Name: "Carol", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "sk-alice"},
		"bob_cli":   {User: "bob", Key: "sk-bob"},
		"carol_cli": {User: "carol", Key: "sk-carol"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	actStore, err := activity.Open(activity.Options{Path: ":memory:"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = actStore.Close() })
	srv, err := proxy.New(cfg, eng, nil, actStore, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.NoError(t, srv.RefreshModels(t.Context()))
	h := srv.Handler()

	// Alice occupies the sole slot.
	firstDone := make(chan int, 1)
	go func() {
		req := httptest.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			"/v1/chat/completions",
			strings.NewReader(`{"model":"m1","stream":true,"messages":[]}`),
		)
		req.Header.Set("Authorization", "Bearer sk-alice")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		firstDone <- rec.Code
	}()
	<-firstStarted

	// Bob queues and waits ~120ms before Alice releases.
	bobDone := make(chan int, 1)
	go func() {
		req := httptest.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			"/v1/chat/completions",
			strings.NewReader(`{"model":"m1","stream":true,"messages":[]}`),
		)
		req.Header.Set("Authorization", "Bearer sk-bob")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		bobDone <- rec.Code
	}()
	require.Eventually(t, func() bool {
		return eng.Snapshot().Pools[0].QueuedRequests == 1
	}, time.Second, 2*time.Millisecond)

	// Carol queues and disconnects while waiting.
	carolCtx, carolCancel := context.WithCancel(t.Context())
	carolDone := make(chan struct{})
	go func() {
		defer close(carolDone)
		req := httptest.NewRequestWithContext(
			carolCtx,
			http.MethodPost,
			"/v1/chat/completions",
			strings.NewReader(`{"model":"m1","stream":true,"messages":[]}`),
		)
		req.Header.Set("Authorization", "Bearer sk-carol")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
	}()
	require.Eventually(t, func() bool {
		return eng.Snapshot().Pools[0].QueuedRequests == 2
	}, time.Second, 2*time.Millisecond)
	carolCancel()
	<-carolDone

	time.Sleep(120 * time.Millisecond)
	close(releaseFirst)
	require.Equal(t, http.StatusOK, <-firstDone)
	require.Equal(t, http.StatusOK, <-bobDone)

	// Verify Bob's TTFT excludes the >=120ms queue wait and Carol's 499 is marked denied (not billed).
	actStore.Flush()
	bobPage := actStore.Query(activity.Query{User: "bob", Limit: 5})
	require.Len(t, bobPage.Events, 1)
	require.GreaterOrEqual(t, bobPage.Events[0].Duration, 100*time.Millisecond)
	require.Less(t, bobPage.Events[0].TTFT, 80*time.Millisecond)

	carolPage := actStore.Query(activity.Query{User: "carol", Limit: 5})
	require.Len(t, carolPage.Events, 1)
	require.True(t, carolPage.Events[0].Denied)
	require.Equal(t, 499, carolPage.Events[0].Status)
	require.Equal(t, "client_canceled", carolPage.Events[0].Reason)

	buckets, err := actStore.LoadActiveTimeBuckets(t.Context(), time.Now().Add(-time.Hour))
	require.NoError(t, err)
	for _, b := range buckets {
		require.NotEqual(t, "carol", b.UserID, "queued client disconnect must not be billed")
	}
}
