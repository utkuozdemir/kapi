package proxy_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
)

func setupKeepaliveProxy(
	t *testing.T,
	upstream http.Handler,
	queueTimeout time.Duration,
) (*proxy.Server, *policy.Engine, *activity.Store) {
	t.Helper()

	return setupKeepaliveProxyWithKey(t, upstream, queueTimeout, "")
}

func setupKeepaliveProxyWithKey(
	t *testing.T,
	upstream http.Handler,
	queueTimeout time.Duration,
	apiKey string,
) (*proxy.Server, *policy.Engine, *activity.Store) {
	t.Helper()
	upSrv := httptest.NewServer(upstream)
	t.Cleanup(upSrv.Close)
	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: upSrv.URL, APIKey: apiKey})
	cfg.Pools = map[string]config.PoolConfig{"mac": {MaxConcurrentRequests: 1, QueueTimeout: &queueTimeout}}
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleMember},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "sk-alice"},
		"bob_cli":   {User: "bob", Key: "sk-bob"},
	}
	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})
	store, err := activity.Open(activity.Options{Path: ":memory:"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	srv, err := proxy.New(cfg, eng, metrics.New(eng, prometheus.NewRegistry()), store, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	return srv, eng, store
}

// syncRecorder is a goroutine-safe ResponseWriter for polling a queued request.
type syncRecorder struct {
	mu       sync.Mutex
	header   http.Header
	code     int
	body     bytes.Buffer
	flushed  bool
	flushCnt int
}

func newSyncRecorder() *syncRecorder {
	return &syncRecorder{header: make(http.Header), code: http.StatusOK}
}
func (r *syncRecorder) Header() http.Header { return r.header }
func (r *syncRecorder) WriteHeader(code int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.code == http.StatusOK && r.body.Len() == 0 {
		r.code = code
	}
}

func (r *syncRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.Write(p)
}

func (r *syncRecorder) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.flushed = true
	r.flushCnt++
}

func (r *syncRecorder) FlushCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.flushCnt
}
func (r *syncRecorder) Code() int { r.mu.Lock(); defer r.mu.Unlock(); return r.code }
func (r *syncRecorder) BodyString() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.String()
}

func (r *syncRecorder) FlushedValue() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.flushed
}

func doSyncAsync(h http.Handler) (chan struct{}, *syncRecorder) {
	rec := newSyncRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequestWithContext(
			context.Background(),
			http.MethodPost,
			"/v1/chat/completions",
			strings.NewReader(`{"model":"m1","stream":true}`),
		)
		req.Header.Set("Authorization", "Bearer sk-bob")
		h.ServeHTTP(rec, req)
	}()
	return done, rec
}

func doAsync(h http.Handler, key, body string) chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequestWithContext(
			context.Background(),
			http.MethodPost,
			"/v1/chat/completions",
			strings.NewReader(body),
		)
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		done <- rec
	}()
	return done
}

func TestQueueKeepaliveStreaming(t *testing.T) {
	var calls atomic.Int32
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	bobStarted := make(chan struct{})
	releaseBob := make(chan struct{})
	up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
		} else {
			close(bobStarted)
			<-releaseBob
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n"))
	})
	srv, eng, _ := setupKeepaliveProxy(t, up, 10*time.Second)
	srv.SetQueueKeepaliveTimings(80*time.Millisecond, 30*time.Millisecond)
	h := srv.Handler()
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	var releaseBobOnce sync.Once
	releaseBobFn := func() { releaseBobOnce.Do(func() { close(releaseBob) }) }
	t.Cleanup(func() { release(); releaseBobFn() })
	first := doAsync(h, "sk-alice", `{"model":"m1","stream":true}`)
	<-firstStarted

	bobDone, bobRec := doSyncAsync(h)
	require.Eventually(
		t,
		func() bool { return eng.Snapshot().Pools[0].QueuedRequests == 1 },
		time.Second,
		5*time.Millisecond,
	)
	// Silence before the initial delay.
	require.False(t, bobRec.FlushedValue())
	require.Empty(t, bobRec.BodyString())
	// First keepalive, then cadence. Wait for the flush itself, not
	// just the body, so a failure here cannot strand the blocked
	// upstream (release is deferred above).
	require.Eventually(
		t,
		func() bool {
			return strings.Count(bobRec.BodyString(), ": keepalive\n\n") >= 1 && bobRec.FlushedValue()
		},
		time.Second,
		5*time.Millisecond,
	)
	require.Eventually(
		t,
		func() bool { return strings.Count(bobRec.BodyString(), ": keepalive\n\n") >= 2 },
		time.Second,
		5*time.Millisecond,
	)
	release()
	// Bob is admitted and waiting on the upstream headers. Keepalives
	// must have stopped: over several intervals, no new comment and
	// no flush may appear.
	select {
	case <-bobStarted:
	case <-time.After(time.Second):
		t.Fatal("bob was not admitted")
	}
	bodyAtAdmission := bobRec.BodyString()
	flushesAtAdmission := bobRec.FlushCount()
	time.Sleep(90 * time.Millisecond)
	require.Equal(t, bodyAtAdmission, bobRec.BodyString())
	require.Equal(t, flushesAtAdmission, bobRec.FlushCount())
	// Now let the relay write: its flush must reach the client
	// through the locked writer's Unwrap chain.
	releaseBobFn()
	require.Eventually(
		t,
		func() bool {
			return strings.Contains(bobRec.BodyString(), `"content":"hi"`) &&
				bobRec.FlushCount() > flushesAtAdmission
		},
		time.Second,
		5*time.Millisecond,
	)
	<-bobDone
	require.Equal(t, http.StatusOK, bobRec.Code())
	require.Contains(t, bobRec.BodyString(), ": keepalive\n\n")
	require.Contains(t, bobRec.BodyString(), `"content":"hi"`)
	require.Equal(t, http.StatusOK, (<-first).Code)
}

func TestQueueKeepaliveTimeoutBecomesSSEError(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var once atomic.Bool
	up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if once.CompareAndSwap(false, true) {
			close(firstStarted)
			<-releaseFirst
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	})
	srv, _, store := setupKeepaliveProxy(t, up, 200*time.Millisecond)
	srv.SetQueueKeepaliveTimings(30*time.Millisecond, 10*time.Millisecond)
	h := srv.Handler()
	go func() { <-doAsync(h, "sk-alice", `{"model":"m1","stream":true}`) }()
	<-firstStarted
	rec := <-doAsync(h, "sk-bob", `{"model":"m1","stream":true}`)
	close(releaseFirst)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), ": keepalive\n\n")
	require.Contains(t, rec.Body.String(), `"code":"pool_busy"`)
	require.NotContains(t, rec.Body.String(), `"error":{"message"`)
	store.Flush()
	page := store.Query(activity.Query{User: "bob", Limit: 5})
	require.Len(t, page.Events, 1)
	require.Equal(t, http.StatusServiceUnavailable, page.Events[0].Status)
	require.Equal(t, "pool_busy", page.Events[0].Reason)
	require.True(t, page.Events[0].Denied)
}

func TestQueueKeepaliveNonStreamingUnchanged(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var once atomic.Bool
	up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if once.CompareAndSwap(false, true) {
			close(firstStarted)
			<-releaseFirst
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"usage":{"prompt_tokens":1}}`))
	})
	srv, _, store := setupKeepaliveProxy(t, up, 120*time.Millisecond)
	srv.SetQueueKeepaliveTimings(20*time.Millisecond, 10*time.Millisecond)
	h := srv.Handler()
	go func() { <-doAsync(h, "sk-alice", `{"model":"m1"}`) }()
	<-firstStarted
	rec := <-doAsync(h, "sk-bob", `{"model":"m1"}`)
	close(releaseFirst)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), `"code":"pool_busy"`)
	require.NotContains(t, rec.Body.String(), "keepalive")
	store.Flush()
	page := store.Query(activity.Query{User: "bob", Limit: 5})
	require.Len(t, page.Events, 1)
	require.Equal(t, http.StatusServiceUnavailable, page.Events[0].Status)
}

func TestQueueKeepaliveUpstreamFailureBecomesSSEError(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var calls atomic.Int32
	up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch calls.Add(1) {
		case 1:
			close(firstStarted)
			<-releaseFirst
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		default:
			// Drop the connection without a response: upstream error.
			if hj, ok := w.(http.Hijacker); ok {
				conn, _, _ := hj.Hijack()
				_ = conn.Close()
			}
		}
	})
	srv, _, store := setupKeepaliveProxy(t, up, 10*time.Second)
	srv.SetQueueKeepaliveTimings(30*time.Millisecond, 10*time.Millisecond)
	h := srv.Handler()
	go func() { <-doAsync(h, "sk-alice", `{"model":"m1","stream":true}`) }()
	<-firstStarted
	bobDone, bobRec := doSyncAsync(h)
	require.Eventually(
		t,
		func() bool { return strings.Contains(bobRec.BodyString(), ": keepalive\n\n") },
		time.Second,
		5*time.Millisecond,
	)
	close(releaseFirst)
	<-bobDone
	require.Equal(t, http.StatusOK, bobRec.Code())
	require.Contains(t, bobRec.BodyString(), `"code":"upstream_error"`)
	store.Flush()
	page := store.Query(activity.Query{User: "bob", Limit: 5})
	require.Len(t, page.Events, 1)
	require.Equal(t, http.StatusBadGateway, page.Events[0].Status)
	require.Equal(t, "upstream_error", page.Events[0].Reason)
}

func TestQueueKeepaliveOnRequeue(t *testing.T) {
	var calls atomic.Int32
	up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusInsufficientStorage)

			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"again\"}}]}\n\ndata: [DONE]\n\n"))
	})
	srv, eng, _ := setupKeepaliveProxy(t, up, 30*time.Second)
	srv.SetQueueKeepaliveTimings(30*time.Millisecond, 30*time.Millisecond)
	h := srv.Handler()
	// Hold the sole slot with a lease, so Bob's requeue has to wait.
	dec, holder := eng.AdmitWait(t.Context(), "alice", "alice_cli", "mac/m1", func() {}, policy.AdmitOptions{})
	require.True(t, dec.Allowed)
	require.NotNil(t, holder)
	require.Eventually(
		t,
		func() bool { return len(eng.Snapshot().ActiveRequests) == 1 },
		time.Second,
		5*time.Millisecond,
	)
	bob := doAsync(h, "sk-bob", `{"model":"m1","stream":true}`)
	// Bob waits behind the holder (which keeps the pool busy for a
	// grace period after release), gets 507, and requeues.
	holder.Release()
	rec := <-bob
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), ": keepalive\n\n")
	require.Contains(t, rec.Body.String(), `"content":"again"`)
	require.Equal(t, int32(2), calls.Load())
}

func TestQueueKeepaliveUpstreamHTTPErrorBecomesSSEError(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	t.Cleanup(release)
	var calls atomic.Int32
	up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"raw_upstream_body":true}`))
	})
	srv, _, store := setupKeepaliveProxy(t, up, 10*time.Second)
	srv.SetQueueKeepaliveTimings(30*time.Millisecond, 10*time.Millisecond)
	h := srv.Handler()
	go func() { <-doAsync(h, "sk-alice", `{"model":"m1","stream":true}`) }()
	<-firstStarted
	bobDone, bobRec := doSyncAsync(h)
	require.Eventually(t, func() bool {
		return strings.Contains(bobRec.BodyString(), ": keepalive\n\n") && bobRec.FlushedValue()
	}, time.Second, 5*time.Millisecond)
	flushes := bobRec.FlushCount()
	release()
	<-bobDone
	require.Equal(t, http.StatusOK, bobRec.Code())
	require.Contains(t, bobRec.BodyString(), `data: {"error":{"code":"upstream_error"`)
	require.NotContains(t, bobRec.BodyString(), "raw_upstream_body")
	require.Greater(t, bobRec.FlushCount(), flushes)
	store.Flush()
	page := store.Query(activity.Query{User: "bob", Limit: 5})
	require.Len(t, page.Events, 1)
	require.Equal(t, http.StatusInternalServerError, page.Events[0].Status)
	require.Equal(t, "upstream_error", page.Events[0].Reason)
}

func TestQueueKeepaliveSecondRetryStatusBecomesSSEError(t *testing.T) {
	var calls atomic.Int32
	up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInsufficientStorage)
	})
	srv, eng, store := setupKeepaliveProxy(t, up, 30*time.Second)
	srv.SetQueueKeepaliveTimings(30*time.Millisecond, 30*time.Millisecond)
	h := srv.Handler()
	dec, holder := eng.AdmitWait(t.Context(), "alice", "alice_cli", "mac/m1", func() {}, policy.AdmitOptions{})
	require.True(t, dec.Allowed)
	require.NotNil(t, holder)
	t.Cleanup(func() { holder.Release() })
	bob := doAsync(h, "sk-bob", `{"model":"m1","stream":true}`)
	holder.Release()
	rec := <-bob
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), ": keepalive\n\n")
	require.Contains(t, rec.Body.String(), `data: {"error":{"code":"upstream_error"`)
	require.Equal(t, int32(2), calls.Load())
	store.Flush()
	page := store.Query(activity.Query{User: "bob", Limit: 5})
	require.Len(t, page.Events, 1)
	require.Equal(t, http.StatusInsufficientStorage, page.Events[0].Status)
	require.Equal(t, "upstream_error", page.Events[0].Reason)
}

func TestQueueKeepaliveModelRevokedBecomesSSEError(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	t.Cleanup(release)
	var once atomic.Bool
	up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if once.CompareAndSwap(false, true) {
			close(firstStarted)
			<-releaseFirst
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	})
	srv, eng, store := setupKeepaliveProxy(t, up, 10*time.Second)
	srv.SetQueueKeepaliveTimings(30*time.Millisecond, 10*time.Millisecond)
	h := srv.Handler()
	go func() { <-doAsync(h, "sk-alice", `{"model":"m1","stream":true}`) }()
	<-firstStarted
	bobDone, bobRec := doSyncAsync(h)
	require.Eventually(t, func() bool {
		return strings.Contains(bobRec.BodyString(), ": keepalive\n\n") && bobRec.FlushedValue()
	}, time.Second, 5*time.Millisecond)
	require.NoError(t, eng.SetUserModelAccessBatch([]policy.UserModelAccessRule{
		{User: "bob", Model: "mac/m1", Access: policy.ModelAccessDeny},
	}))
	release()
	<-bobDone
	require.Equal(t, http.StatusOK, bobRec.Code())
	require.Contains(t, bobRec.BodyString(), `data: {"error":{"code":"model_not_found"`)
	require.Contains(t, bobRec.BodyString(), `model \"m1\" does not exist`)
	require.NotContains(t, bobRec.BodyString(), `model \"mac/m1\" does not exist`)
	store.Flush()
	page := store.Query(activity.Query{User: "bob", Limit: 5})
	require.Len(t, page.Events, 1)
	require.Equal(t, http.StatusNotFound, page.Events[0].Status)
	require.Equal(t, "model_not_found", page.Events[0].Reason)
	require.True(t, page.Events[0].Denied)
}

func TestQueueKeepaliveUpstreamRateLimitBecomesSSEError(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	t.Cleanup(release)
	var calls atomic.Int32
	up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"slow down"}}`))
	})
	srv, _, store := setupKeepaliveProxyWithKey(t, up, 10*time.Second, "sk-upstream")
	srv.SetQueueKeepaliveTimings(30*time.Millisecond, 10*time.Millisecond)
	h := srv.Handler()
	go func() { <-doAsync(h, "sk-alice", `{"model":"m1","stream":true}`) }()
	<-firstStarted
	bobDone, bobRec := doSyncAsync(h)
	require.Eventually(t, func() bool {
		return strings.Contains(bobRec.BodyString(), ": keepalive\n\n") && bobRec.FlushedValue()
	}, time.Second, 5*time.Millisecond)
	release()
	<-bobDone
	require.Equal(t, http.StatusOK, bobRec.Code())
	require.Contains(t, bobRec.BodyString(), `data: {"error":{"code":"upstream_rate_limit"`)
	require.NotContains(t, bobRec.BodyString(), `"message":"slow down"`)
	store.Flush()
	page := store.Query(activity.Query{User: "bob", Limit: 5})
	require.Len(t, page.Events, 1)
	require.Equal(t, http.StatusTooManyRequests, page.Events[0].Status)
	require.Equal(t, "upstream_rate_limit", page.Events[0].Reason)
}

func TestQueueKeepaliveLateJSONErrorBecomesSSEError(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	t.Cleanup(release)
	var calls atomic.Int32
	up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":{"message":"late failure"}}`))
	})
	srv, _, store := setupKeepaliveProxy(t, up, 10*time.Second)
	srv.SetQueueKeepaliveTimings(30*time.Millisecond, 10*time.Millisecond)
	h := srv.Handler()
	go func() { <-doAsync(h, "sk-alice", `{"model":"m1","stream":true}`) }()
	<-firstStarted
	bobDone, bobRec := doSyncAsync(h)
	require.Eventually(t, func() bool {
		return strings.Contains(bobRec.BodyString(), ": keepalive\n\n") && bobRec.FlushedValue()
	}, time.Second, 5*time.Millisecond)
	release()
	<-bobDone
	require.Equal(t, http.StatusOK, bobRec.Code())
	require.Contains(t, bobRec.BodyString(), `data: {"error":{"code":"upstream_error"`)
	require.NotContains(t, bobRec.BodyString(), `"message":"late failure"`)
	store.Flush()
	page := store.Query(activity.Query{User: "bob", Limit: 5})
	require.Len(t, page.Events, 1)
	require.Equal(t, http.StatusBadGateway, page.Events[0].Status)
	require.Equal(t, "upstream_error", page.Events[0].Reason)
	require.True(t, page.Events[0].Stream)
}

func TestQueueKeepaliveInterruptedStreamBecomesSSEError(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	t.Cleanup(release)
	var calls atomic.Int32
	up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		if hj, ok := w.(http.Hijacker); ok {
			conn, _, _ := hj.Hijack()
			_ = conn.Close()
		}
	})
	srv, _, store := setupKeepaliveProxy(t, up, 10*time.Second)
	srv.SetQueueKeepaliveTimings(30*time.Millisecond, 10*time.Millisecond)
	h := srv.Handler()
	go func() { <-doAsync(h, "sk-alice", `{"model":"m1","stream":true}`) }()
	<-firstStarted
	bobDone, bobRec := doSyncAsync(h)
	require.Eventually(t, func() bool {
		return strings.Contains(bobRec.BodyString(), ": keepalive\n\n") && bobRec.FlushedValue()
	}, time.Second, 5*time.Millisecond)
	release()
	<-bobDone
	require.Equal(t, http.StatusOK, bobRec.Code())
	require.Contains(t, bobRec.BodyString(), `"content":"partial"`)
	require.Contains(t, bobRec.BodyString(), `data: {"error":{"code":"stream_interrupted"`)
	store.Flush()
	page := store.Query(activity.Query{User: "bob", Limit: 5})
	require.Len(t, page.Events, 1)
	require.Equal(t, http.StatusBadGateway, page.Events[0].Status)
	require.Equal(t, "stream_interrupted", page.Events[0].Reason)
	require.True(t, page.Events[0].Stream)
}

func TestQueueKeepaliveStopPreventsLateComment(t *testing.T) {
	rec := newSyncRecorder()
	stop := proxy.StartQueueKeepaliveForTest(rec, 50*time.Millisecond, 10*time.Millisecond)
	require.False(t, stop())
	time.Sleep(90 * time.Millisecond)
	require.Empty(t, rec.BodyString())
	require.Zero(t, rec.FlushCount())
}

func TestQueueKeepaliveStopAfterInitialDelay(t *testing.T) {
	rec := newSyncRecorder()
	stop := proxy.StartQueueKeepaliveForTest(rec, time.Millisecond, 10*time.Millisecond)
	require.Eventually(t, func() bool {
		return strings.Contains(rec.BodyString(), ": keepalive\n\n")
	}, time.Second, 5*time.Millisecond)
	require.True(t, stop())
	body := rec.BodyString()
	flushes := rec.FlushCount()
	time.Sleep(40 * time.Millisecond)
	require.Equal(t, body, rec.BodyString())
	require.Equal(t, flushes, rec.FlushCount())
}

func TestQueueKeepalivePassthroughPreservesStreamInActivity(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	t.Cleanup(release)
	var calls atomic.Int32
	up := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("plain"))
	})
	srv, _, store := setupKeepaliveProxy(t, up, 10*time.Second)
	srv.SetQueueKeepaliveTimings(30*time.Millisecond, 10*time.Millisecond)
	h := srv.Handler()
	go func() { <-doAsync(h, "sk-alice", `{"model":"m1","stream":true}`) }()
	<-firstStarted
	bobDone, bobRec := doSyncAsync(h)
	require.Eventually(t, func() bool {
		return strings.Contains(bobRec.BodyString(), ": keepalive\n\n") && bobRec.FlushedValue()
	}, time.Second, 5*time.Millisecond)
	release()
	<-bobDone
	require.Contains(t, bobRec.BodyString(), "plain")
	store.Flush()
	page := store.Query(activity.Query{User: "bob", Limit: 5})
	require.Len(t, page.Events, 1)
	require.True(t, page.Events[0].Stream)
}
