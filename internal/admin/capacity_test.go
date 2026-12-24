package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	portalapi "github.com/utkuozdemir/kapi/api/portal"
	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func newCapacityTestServer(t *testing.T) (*httptest.Server, *admin.Server, *policy.Engine) {
	t.Helper()

	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
	cfg.DefaultUpstreams = []string{"mac"}
	cfg.Pools = map[string]config.PoolConfig{"mac": {MaxConcurrentRequests: 1, QueueTimeout: new(10 * time.Second)}}
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleMember},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "k-a"},
		"bob_cli":   {User: "bob", Key: "k-b"},
	}

	statePath := filepath.Join(t.TempDir(), "state.yaml")
	eng, err := policy.New(cfg, statePath, time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})

	store, err := activity.Open(activity.Options{Path: ":memory:", Capacity: 50})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	srv, err := admin.New(eng, nil, store, nil)
	require.NoError(t, err)
	srv.SetMeta(admin.Meta{Version: "test", Config: &cfg})

	ts := httptest.NewServer(srv.LocalHandler())
	t.Cleanup(ts.Close)

	return ts, srv, eng
}

func getStatusMap(t *testing.T, url string) map[string]any {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var st map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&st))

	return st
}

func TestPoolCapacityAPIAndStatusQueue(t *testing.T) {
	ts, srv, eng := newCapacityTestServer(t)

	// Single-pool status always includes pools.
	st := getStatusMap(t, ts.URL+"/api/v1/status")
	pools, ok := st["pools"].([]any)
	require.True(t, ok)
	require.Len(t, pools, 1)

	// Update pool capacity.
	doJSON := func(method, path, body string) int {
		t.Helper()
		req, reqErr := http.NewRequestWithContext(
			context.Background(),
			method,
			ts.URL+path,
			bytes.NewBufferString(body),
		)
		require.NoError(t, reqErr)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		r, doErr := http.DefaultClient.Do(req)
		require.NoError(t, doErr)
		_ = r.Body.Close()

		return r.StatusCode
	}

	require.Equal(t, http.StatusNoContent, doJSON(
		http.MethodPut,
		"/api/v1/pools/mac/capacity",
		`{"max_concurrent_requests":2,"queue_timeout":"45s"}`,
	))
	require.Equal(t, http.StatusBadRequest, doJSON(
		http.MethodPut,
		"/api/v1/pools/mac/capacity",
		`{"max_concurrent_requests":-1,"queue_timeout":"30s"}`,
	))
	queueTimeout := func() time.Duration { return eng.Snapshot().Pools[0].QueueTimeout }
	require.Equal(t, http.StatusNoContent, doJSON(
		http.MethodPut,
		"/api/v1/pools/mac/capacity",
		`{"max_concurrent_requests":3}`,
	))
	require.Equal(t, 45*time.Second, queueTimeout(), "without a value the queue stays as it is")
	require.Equal(t, http.StatusNoContent, doJSON(
		http.MethodPut,
		"/api/v1/pools/mac/capacity",
		`{"max_concurrent_requests":3,"queue_timeout":"0s"}`,
	))
	require.Zero(t, queueTimeout())
	require.Equal(t, http.StatusNotFound, doJSON(
		http.MethodPut,
		"/api/v1/pools/missing/capacity",
		`{"max_concurrent_requests":2}`,
	))

	// Park one waiter and confirm admin status exposes queue rows.
	require.Equal(t, http.StatusNoContent, doJSON(
		http.MethodPut,
		"/api/v1/pools/mac/capacity",
		`{"max_concurrent_requests":1,"queue_timeout":"30s"}`,
	))
	_, l1 := eng.AdmitWait(t.Context(), "alice", "alice_cli", "mac/m1", func() {}, policy.AdmitOptions{})
	require.NotNil(t, l1)

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = eng.AdmitWait(t.Context(), "bob", "bob_cli", "mac/m1", func() {}, policy.AdmitOptions{})
	}()
	require.Eventually(t, func() bool {
		return len(eng.Snapshot().QueuedRequests) == 1
	}, time.Second, 2*time.Millisecond)

	st = getStatusMap(t, ts.URL+"/api/v1/status")
	qRows, ok := st["queue"].([]any)
	require.True(t, ok)
	require.Len(t, qRows, 1)

	// Member portal status exposes aggregate queued_requests and max, never admin queue rows.
	portalReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/me/status", nil)
	portalRec := httptest.NewRecorder()
	srv.ServePortal(
		portalRec,
		portalReq,
		admin.PortalCaller{UserID: "alice", UserName: "Alice", Role: config.RoleMember},
	)
	require.Equal(t, http.StatusOK, portalRec.Code)
	var portalSt map[string]any
	require.NoError(t, json.Unmarshal(portalRec.Body.Bytes(), &portalSt))
	require.NotContains(t, portalSt, "queue")
	portalPool := portalSt["pools"].([]any)[0].(map[string]any)
	require.InDelta(t, 1.0, portalPool["concurrency"].(map[string]any)["max"], 0.001)
	require.InDelta(t, 1.0, portalPool["queued_requests"], 0.001)

	// Admin cancel on queued waiter works via DELETE /api/v1/requests/{id}.
	qRow := qRows[0].(map[string]any)
	qid := int64(qRow["id"].(float64))
	require.Equal(
		t,
		http.StatusNoContent,
		doJSON(http.MethodDelete, "/api/v1/requests/"+strconv.FormatInt(qid, 10), ""),
	)
	<-done
	l1.Release()

	// Reset is idempotent.
	require.Equal(t, http.StatusNoContent, doJSON(http.MethodDelete, "/api/v1/pools/mac/capacity", ""))
	require.Equal(t, http.StatusNoContent, doJSON(http.MethodDelete, "/api/v1/pools/mac/capacity", ""))
	require.Equal(t, http.StatusNotFound, doJSON(http.MethodDelete, "/api/v1/pools/missing/capacity", ""))
}

func TestPortalMultiPoolQueuedRequestsNoAdminQueue(t *testing.T) {
	cfg := config.Default()
	qTimeout := 10 * time.Second
	cfg.Pools = map[string]config.PoolConfig{
		"alpha": {
			Name:                  "Alpha",
			MaxConcurrentRequests: 1,
			QueueTimeout:          &qTimeout,
		},
		"beta": {
			Name:                  "Beta",
			MaxConcurrentRequests: 1,
			QueueTimeout:          &qTimeout,
		},
	}
	cfg.Upstreams = map[string]config.UpstreamConfig{
		"up_a": {Name: "Up A", URL: "http://127.0.0.1:8001", Pool: "alpha"},
		"up_b": {Name: "Up B", URL: "http://127.0.0.1:8002", Pool: "beta"},
	}
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleMember},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "k-a"},
		"bob_cli":   {User: "bob", Key: "k-b"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"up_a/m1", "up_b/m2"})
	srv, err := admin.New(eng, nil, nil, nil)
	require.NoError(t, err)
	srv.SetMeta(admin.Meta{Version: "test", Config: &cfg})

	_, l1 := eng.AdmitWait(
		t.Context(),
		"alice",
		"alice_cli",
		"up_a/m1",
		func() {},
		policy.AdmitOptions{},
	)
	require.NotNil(t, l1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = eng.AdmitWait(
			t.Context(),
			"bob",
			"bob_cli",
			"up_a/m1",
			func() {},
			policy.AdmitOptions{},
		)
	}()
	require.Eventually(t, func() bool {
		return len(eng.Snapshot().QueuedRequests) == 1
	}, time.Second, 2*time.Millisecond)

	portalReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/me/status", nil)
	portalRec := httptest.NewRecorder()
	srv.ServePortal(
		portalRec,
		portalReq,
		admin.PortalCaller{UserID: "alice", UserName: "Alice", Role: config.RoleMember},
	)
	require.Equal(t, http.StatusOK, portalRec.Code)
	var portalSt map[string]any
	require.NoError(t, json.Unmarshal(portalRec.Body.Bytes(), &portalSt))
	require.NotContains(t, portalSt, "queue")

	portalPools, ok := portalSt["pools"].([]any)
	require.True(t, ok)
	require.Len(t, portalPools, 2)
	var foundAlpha bool
	for _, item := range portalPools {
		g := item.(map[string]any)
		if g["id"] == "alpha" {
			foundAlpha = true
			require.InDelta(t, 1.0, g["queued_requests"], 0.001)
		}
	}
	require.True(t, foundAlpha)

	l1.Release()
	<-done
}

func TestPortalActiveUsersOnlyInOwnPools(t *testing.T) {
	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{
		"mac": {URL: "http://127.0.0.1:8001"},
		"pc":  {URL: "http://127.0.0.1:8002"},
	}
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "k-a"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/qwen3", "pc/flux"})
	require.NoError(t, eng.SetModelMemberEnabled("mac/qwen3", true))
	srv, err := admin.New(eng, nil, nil, nil)
	require.NoError(t, err)
	srv.SetMeta(admin.Meta{Version: "test", Config: &cfg})

	bobStatus := func() portalapi.MemberStatus {
		rec := httptest.NewRecorder()
		srv.ServePortal(
			rec,
			httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/me/status", nil),
			admin.PortalCaller{UserID: "bob", UserName: "Bob", Role: config.RoleMember},
		)
		var st portalapi.MemberStatus
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &st))

		return st
	}
	activeUsers := func() []string { return bobStatus().ActiveUsers }

	_, lease := eng.Admit("alice", "alice_cli", "pc/flux", func() {})
	require.NotNil(t, lease)
	defer lease.Release()
	require.Empty(t, activeUsers(), "bob cannot use a model in the pool pc")

	_, lease2 := eng.Admit("alice", "alice_cli", "mac/qwen3", func() {})
	require.NotNil(t, lease2)
	defer lease2.Release()
	require.Equal(t, []string{"User #1"}, activeUsers())

	require.Len(t, bobStatus().Pools, 1)
	require.Equal(t, "mac", bobStatus().Upstreams[0].Id)
	require.Len(t, bobStatus().Upstreams, 1)

	require.NoError(t, eng.SetModelMemberEnabled("mac/qwen3", false))
	require.Empty(t, bobStatus().Pools, "without a model there is no pool")
	require.Empty(t, bobStatus().Upstreams)
}

func FuzzPoolCapacityAPI(f *testing.F) {
	f.Add([]byte(`{"max_concurrent_requests":2,"queue_timeout":"30s"}`))
	f.Add([]byte(`{"max_concurrent_requests":0}`))
	f.Add([]byte(`{"max_concurrent_requests":-1}`))
	f.Add([]byte(`{`))

	f.Fuzz(func(t *testing.T, payload []byte) {
		cfg := config.Default()
		cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
		cfg.DefaultUpstreams = []string{"mac"}
		cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleMember}}
		cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "k-a"}}
		eng, err := policy.New(cfg, "", time.Now)
		require.NoError(t, err)
		store, err := activity.Open(activity.Options{Path: ":memory:", Capacity: 10})
		require.NoError(t, err)
		defer func() { _ = store.Close() }()
		srv, err := admin.New(eng, nil, store, nil)
		require.NoError(t, err)

		req := httptest.NewRequestWithContext(
			context.Background(),
			http.MethodPut,
			"/api/v1/pools/mac/capacity",
			bytes.NewReader(payload),
		)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.LocalHandler().ServeHTTP(w, req)

		require.Contains(t, []int{http.StatusNoContent, http.StatusBadRequest, http.StatusUnsupportedMediaType}, w.Code)
	})
}
