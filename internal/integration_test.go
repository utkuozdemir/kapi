package internal_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
	"github.com/utkuozdemir/kapi/web"
)

type testStack struct {
	cfg      config.Config
	engine   *policy.Engine
	proxySrv *proxy.Server
	adminSrv *admin.Server
	proxyTS  *httptest.Server
	adminTS  *httptest.Server
	state    string
}

func newTestStack(t *testing.T, upstreamURL, stateFile string) *testStack {
	t.Helper()

	cfg := config.Default()
	cfg.StateFile = stateFile
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: upstreamURL}}
	cfg.DefaultUpstreams = []string{"mac"}
	cfg.StripModelPrefixes = []string{"mac-studio/"}
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{
		"admin": {Name: "Admin", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"admin_cli": {User: "admin", Key: "k-admin"},
		"bob_web":   {User: "bob", Key: "k-bob"},
	}

	engine, err := policy.New(cfg, stateFile, time.Now)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}

	reg := prometheus.NewRegistry()
	col := metrics.New(engine, reg)
	logger := slog.New(slog.DiscardHandler)

	actStore := activity.NewStore(cfg.Storage.ActivityBufferSize, time.Now)
	t.Cleanup(func() { _ = actStore.Close() })
	proxySrv, err := proxy.New(cfg, engine, col, actStore, logger)
	if err != nil {
		t.Fatalf("proxy.New: %v", err)
	}

	adminSrv, err := admin.New(engine, reg, actStore, logger)
	if err != nil {
		t.Fatalf("admin.New: %v", err)
	}
	adminSrv.SetMeta(admin.Meta{Version: "v0.2.0-test"})

	proxyTS := httptest.NewServer(proxySrv.Handler())
	adminTS := httptest.NewServer(adminSrv.Handler())
	t.Cleanup(func() {
		proxyTS.Close()
		adminTS.Close()
	})

	return &testStack{
		cfg:      cfg,
		engine:   engine,
		proxySrv: proxySrv,
		adminSrv: adminSrv,
		proxyTS:  proxyTS,
		adminTS:  adminTS,
		state:    stateFile,
	}
}

type mockUpstreamState struct {
	mu              sync.Mutex
	sawStreamOpt    bool
	lastChatModel   string
	modelsList      []string
	releaseSlow     chan struct{}
	slowStarted     chan struct{}
	releaseCancel   chan struct{}
	cancelStarted   chan struct{}
	adminAttempts   atomic.Int32
	slowOnce        sync.Once
	cancelStartOnce sync.Once
}

func newMockUpstream(t *testing.T) (*httptest.Server, *mockUpstreamState) {
	t.Helper()

	st := &mockUpstreamState{
		modelsList:    []string{"m-alpha", "m-beta"},
		releaseSlow:   make(chan struct{}),
		slowStarted:   make(chan struct{}),
		releaseCancel: make(chan struct{}),
		cancelStarted: make(chan struct{}),
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			st.serveModels(w)
		case "/v1/chat/completions":
			st.serveChat(w, r)
		case "/v1/messages":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"usage":{"input_tokens":100,"cache_read_input_tokens":40,"output_tokens":25}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)

	return ts, st
}

func (st *mockUpstreamState) serveModels(w http.ResponseWriter) {
	st.mu.Lock()
	list := append([]string(nil), st.modelsList...)
	st.mu.Unlock()

	type item struct {
		ID string `json:"id"`
	}
	type resp struct {
		Object string `json:"object"`
		Data   []item `json:"data"`
	}

	out := resp{Object: "list", Data: make([]item, 0, len(list))}
	for _, id := range list {
		out.Data = append(out.Data, item{ID: id})
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(out); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (st *mockUpstreamState) serveChat(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)

	var reqMeta struct {
		Model         string `json:"model"`
		StreamOptions *struct {
			IncludeUsage bool `json:"include_usage"`
		} `json:"stream_options"`
	}
	if json.Unmarshal(body, &reqMeta) == nil {
		st.mu.Lock()
		st.lastChatModel = reqMeta.Model
		if reqMeta.StreamOptions != nil && reqMeta.StreamOptions.IncludeUsage {
			st.sawStreamOpt = true
		}
		st.mu.Unlock()
	}

	if bytes.Contains(body, []byte(`"slow-drain"`)) {
		st.slowOnce.Do(func() { close(st.slowStarted) })
		select {
		case <-st.releaseSlow:
		case <-r.Context().Done():
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"usage":{"prompt_tokens":10,"completion_tokens":5}}`))

		return
	}

	if bytes.Contains(body, []byte(`"cancel-me"`)) {
		st.cancelStartOnce.Do(func() { close(st.cancelStarted) })
		select {
		case <-st.releaseCancel:
		case <-r.Context().Done():
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"usage":{"prompt_tokens":1,"completion_tokens":1}}`))

		return
	}

	if bytes.Contains(body, []byte(`"trigger-507"`)) && st.adminAttempts.Add(1) == 1 {
		w.WriteHeader(http.StatusInsufficientStorage)
		_, _ = w.Write([]byte(`{"error":"busy"}`))

		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"))
	_, _ = w.Write([]byte("data: {\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":8}}\n\n"))
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
}

func TestIntegrationEndToEnd(t *testing.T) {
	t.Parallel()

	upstream, st := newMockUpstream(t)
	stateFile := filepath.Join(t.TempDir(), "state.yaml")
	stack := newTestStack(t, upstream.URL, stateFile)

	if err := stack.proxySrv.RefreshModels(context.Background()); err != nil {
		t.Fatalf("RefreshModels: %v", err)
	}

	verifyStreamingAndMetrics(t, stack, st)
	verifyRequeueAndCancel(t, stack, st)
	verifyModelsAndPersistence(t, stack, st, stateFile)
}

func verifyStreamingAndMetrics(t *testing.T, stack *testStack, st *mockUpstreamState) {
	t.Helper()

	sseResp := doProxyPost(t, stack.proxyTS.URL+"/openai/chat/completions", "k-bob",
		`{"model":"mac-studio/m-alpha","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", sseResp.StatusCode)
	}
	_ = sseResp.Body.Close()

	st.mu.Lock()
	spliced := st.sawStreamOpt
	gotModel := st.lastChatModel
	st.mu.Unlock()
	if !spliced {
		t.Fatal("expected stream_options.include_usage to be spliced")
	}
	if gotModel != "m-alpha" {
		t.Fatalf("upstream received model %q, want %q", gotModel, "m-alpha")
	}

	anthResp := doProxyPost(t, stack.proxyTS.URL+"/v1/messages", "k-bob",
		`{"model":"m-alpha","messages":[{"role":"user","content":"hi"}]}`)
	if anthResp.StatusCode != http.StatusOK {
		t.Fatalf("Anthropic status = %d, want 200", anthResp.StatusCode)
	}
	_ = anthResp.Body.Close()

	metricsText := doGetText(t, stack.adminTS.URL+"/metrics")
	if !strings.Contains(
		metricsText,
		`kapi_input_tokens_total{client="bob_web",model="mac/m-alpha",user="bob"} 152`,
	) {
		t.Fatalf("missing expected input tokens metric in:\n%s", metricsText)
	}
	if !strings.Contains(
		metricsText,
		`kapi_cache_read_input_tokens_total{client="bob_web",model="mac/m-alpha",user="bob"} 40`,
	) {
		t.Fatalf("missing expected cache_read tokens metric in:\n%s", metricsText)
	}
	if !strings.Contains(
		metricsText,
		`kapi_output_tokens_total{client="bob_web",model="mac/m-alpha",user="bob"} 33`,
	) {
		t.Fatalf("missing expected output tokens metric in:\n%s", metricsText)
	}
}

func verifyRequeueAndCancel(t *testing.T, stack *testStack, st *mockUpstreamState) {
	t.Helper()

	bobDone := make(chan int, 1)
	go func() {
		resp := doProxyPost(t, stack.proxyTS.URL+"/v1/chat/completions", "k-bob",
			`{"model":"m-alpha","messages":[{"role":"user","content":"slow-drain"}]}`)
		bobDone <- resp.StatusCode
		_ = resp.Body.Close()
	}()
	<-st.slowStarted

	// With high access, the admin does not have to wait until the short pause after Bob's request is over.
	doAdminAPI(
		t,
		http.MethodPut,
		stack.adminTS.URL+"/api/v1/users/admin/access-level",
		`{"level":"high","pool":"mac"}`,
	)

	adminDone := make(chan int, 1)
	go func() {
		resp := doProxyPost(t, stack.proxyTS.URL+"/v1/chat/completions", "k-admin",
			`{"model":"m-alpha","stream":true,"messages":[{"role":"user","content":"trigger-507"}]}`)
		adminDone <- resp.StatusCode
		_ = resp.Body.Close()
	}()

	time.Sleep(100 * time.Millisecond)
	close(st.releaseSlow)

	if code := <-bobDone; code != http.StatusOK {
		t.Fatalf("bob slow-drain status = %d, want 200", code)
	}
	if code := <-adminDone; code != http.StatusOK {
		t.Fatalf("admin 507 retry status = %d, want 200", code)
	}

	cancelDone := make(chan struct {
		code    int
		noRetry string
	}, 1)
	go func() {
		resp := doProxyPost(t, stack.proxyTS.URL+"/v1/chat/completions", "k-bob",
			`{"model":"m-alpha","messages":[{"role":"user","content":"cancel-me"}]}`)
		cancelDone <- struct {
			code    int
			noRetry string
		}{code: resp.StatusCode, noRetry: resp.Header.Get("X-Should-Retry")}
		_ = resp.Body.Close()
	}()
	<-st.cancelStarted

	snap := stack.engine.Snapshot()
	if len(snap.ActiveRequestList) != 1 {
		t.Fatalf("expected 1 active request, got %d", len(snap.ActiveRequestList))
	}
	doAdminAPI(t, http.MethodDelete,
		stack.adminTS.URL+"/api/v1/requests/"+strconv.FormatUint(snap.ActiveRequestList[0].ID, 10), "")
	if res := <-cancelDone; res.code != http.StatusServiceUnavailable || res.noRetry != "false" {
		t.Fatalf("canceled request = %+v, want status 503 with X-Should-Retry=false", res)
	}
	close(st.releaseCancel)
}

func verifyModelsAndPersistence(t *testing.T, stack *testStack, st *mockUpstreamState, stateFile string) {
	t.Helper()

	doAdminAPI(t, http.MethodPatch, stack.adminTS.URL+"/api/v1/models", `{"all":true,"member_enabled":false}`)
	if stack.engine.IsModelAllowedForUser("bob", "mac/m-alpha") ||
		stack.engine.IsModelAllowedForUser("bob", "mac/m-beta") {
		t.Fatal("expected all models to be admin-only after bulk false")
	}

	st.mu.Lock()
	st.modelsList = []string{"m-alpha"}
	st.mu.Unlock()
	if err := stack.proxySrv.RefreshModels(context.Background()); err != nil {
		t.Fatalf("second RefreshModels: %v", err)
	}

	snap := stack.engine.Snapshot()
	if len(snap.StaleModels) != 1 || snap.StaleModels[0] != "mac/m-beta" {
		t.Fatalf("StaleModels = %v, want [mac/m-beta]", snap.StaleModels)
	}
	doAdminAPI(t, http.MethodDelete, stack.adminTS.URL+"/api/v1/models?model=mac/m-beta", "")

	reloaded, err := policy.New(stack.cfg, stateFile, time.Now)
	if err != nil {
		t.Fatalf("reload policy.New: %v", err)
	}
	reloaded.UpdateDiscoveredModels([]string{"mac/m-alpha"})
	if reloaded.IsModelAllowedForUser("bob", "mac/m-alpha") {
		t.Fatal("expected m-alpha admin-only state to persist across restart")
	}
	if len(reloaded.Snapshot().StaleModels) != 0 {
		t.Fatalf("expected pruned m-beta to stay gone after restart, got %v", reloaded.Snapshot().StaleModels)
	}

	distFS, fsErr := web.DistFS()
	if fsErr != nil {
		t.Fatalf("web.DistFS: %v", fsErr)
	}
	if web.HasBuild(distFS) {
		pageHTML := doGetText(t, stack.adminTS.URL+"/")
		if !strings.Contains(pageHTML, `<div id="app">`) {
			t.Fatal("admin page missing SPA root element")
		}
	} else {
		resp, getErr := http.Get(stack.adminTS.URL + "/") //nolint:noctx // test helper
		if getErr != nil {
			t.Fatalf("GET /: %v", getErr)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 without built UI, got %d", resp.StatusCode)
		}
	}

	statusJSON := doGetText(t, stack.adminTS.URL+"/api/v1/status")
	if !strings.Contains(statusJSON, `"version":"v0.2.0-test"`) {
		t.Fatalf("admin status API missing version: %s", statusJSON)
	}

	activityJSON := doGetText(t, stack.adminTS.URL+"/api/v1/activity?limit=5")
	if !strings.Contains(activityJSON, `"events":[`) {
		t.Fatalf("admin activity API missing events: %s", activityJSON)
	}
}

func doProxyPost(t *testing.T, target, key, body string) *http.Response {
	t.Helper()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, target, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("proxy post %s: %v", target, err)
	}

	return resp
}

func doAdminAPI(t *testing.T, method, target, body string) {
	t.Helper()

	req, err := http.NewRequestWithContext(context.Background(), method, target, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new admin API request: %v", err)
	}

	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("admin API %s %s: %v", method, target, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("admin API %s %s status = %d, want 204", method, target, resp.StatusCode)
	}
}

func TestEndToEndTrustedHeaderListener(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"m-alpha"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	}))
	t.Cleanup(up.Close)

	cfg := config.Default()
	cfg.TrustedProxyListen = "127.0.0.1:8081"
	cfg.TrustedHeader = "Tailscale-User-Login"
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: up.URL}}
	cfg.DefaultUpstreams = []string{"mac"}
	cfg.Users = map[string]config.UserConfig{
		"admin": {Name: "Admin", Role: config.RoleAdmin},
		"carol": {Name: "Carol", Role: config.RoleMember, Identity: "carol@example.com"},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"admin_cli": {User: "admin", Key: "k-admin"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	reg := prometheus.NewRegistry()
	col := metrics.New(eng, reg)
	proxySrv, err := proxy.New(cfg, eng, col, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("proxy.New: %v", err)
	}
	adminSrv, err := admin.New(eng, reg, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("admin.New: %v", err)
	}
	if err := proxySrv.RefreshModels(context.Background()); err != nil {
		t.Fatalf("RefreshModels: %v", err)
	}
	if err := eng.SetModelMemberEnabled("mac/m-alpha", true); err != nil {
		t.Fatalf("SetModelMemberEnabled: %v", err)
	}

	proxyTS := httptest.NewServer(proxySrv.Handler())
	t.Cleanup(proxyTS.Close)
	trustedTS := httptest.NewServer(proxySrv.TrustedHeaderHandler())
	t.Cleanup(trustedTS.Close)
	adminTS := httptest.NewServer(adminSrv.Handler())
	t.Cleanup(adminTS.Close)

	// Carol succeeds via trusted header without any API key.
	req, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodPost,
		trustedTS.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"m-alpha"}`),
	)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Tailscale-User-Login", "carol@example.com")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("trusted post: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("carol trusted status = %d, want 200", resp.StatusCode)
	}

	// The admin gets exclusive access, and Carol checks /v1/kapi/status.
	doAdminAPI(
		t,
		http.MethodPut,
		adminTS.URL+"/api/v1/users/admin/access-level",
		`{"level":"exclusive","pool":"mac"}`,
	)

	statusReq, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodGet,
		trustedTS.URL+"/v1/kapi/status",
		nil,
	)
	if err != nil {
		t.Fatalf("new status request: %v", err)
	}
	statusReq.Header.Set("Tailscale-User-Login", "carol@example.com")
	statusResp, err := http.DefaultClient.Do(statusReq)
	if err != nil {
		t.Fatalf("trusted status: %v", err)
	}
	statusBody, _ := io.ReadAll(statusResp.Body)
	_ = statusResp.Body.Close()
	if statusResp.StatusCode != http.StatusOK {
		t.Fatalf("carol /v1/kapi/status = %d, want 200", statusResp.StatusCode)
	}
	if !strings.Contains(string(statusBody), `"status":"exclusive_by_other"`) ||
		!strings.Contains(string(statusBody), `"m-alpha"`) {
		t.Fatalf("unexpected /v1/kapi/status body: %s", string(statusBody))
	}

	req2, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodPost,
		trustedTS.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"m-alpha"}`),
	)
	if err != nil {
		t.Fatalf("new request 2: %v", err)
	}
	req2.Header.Set("Tailscale-User-Login", "carol@example.com")
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("trusted post 2: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("carol during exclusive access status = %d, want 503", resp2.StatusCode)
	}

	metricsText := doGetText(t, adminTS.URL+"/metrics")
	if !strings.Contains(metricsText, `client="carol_trusted"`) ||
		!strings.Contains(metricsText, `user="carol"`) ||
		!strings.Contains(metricsText, `kapi_user_info{name="Carol",user="carol"} 1`) {
		t.Fatalf("expected carol_trusted / carol / kapi_user_info metrics in /metrics output")
	}

	// Enable maintenance mode: new inference returns 503 and /v1/kapi/status reports maintenance.
	doAdminAPI(t, http.MethodPut, adminTS.URL+"/api/v1/maintenance", `{"reason":"restarting oMLX"}`)
	maintReq, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodGet,
		trustedTS.URL+"/v1/kapi/status",
		nil,
	)
	if err != nil {
		t.Fatalf("new maint status request: %v", err)
	}
	maintReq.Header.Set("Tailscale-User-Login", "carol@example.com")
	maintResp, err := http.DefaultClient.Do(maintReq)
	if err != nil {
		t.Fatalf("maint status: %v", err)
	}
	maintBody, _ := io.ReadAll(maintResp.Body)
	_ = maintResp.Body.Close()
	if !strings.Contains(string(maintBody), `"status":"maintenance"`) ||
		!strings.Contains(string(maintBody), `"reason":"restarting oMLX"`) {
		t.Fatalf("unexpected maintenance status body: %s", string(maintBody))
	}
	doAdminAPI(t, http.MethodDelete, adminTS.URL+"/api/v1/maintenance", "")
}

func TestEndToEndMaintenanceDrain(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"m-alpha"}]}`))
			return
		}
		close(started)
		<-release
		_, _ = w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":3}}`))
	}))
	t.Cleanup(up.Close)

	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: up.URL}}
	cfg.DefaultUpstreams = []string{"mac"}
	cfg.Users = map[string]config.UserConfig{
		"admin": {Name: "Admin", Role: config.RoleAdmin},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"admin_cli": {User: "admin", Key: "k-admin"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	reg := prometheus.NewRegistry()
	col := metrics.New(eng, reg)
	proxySrv, err := proxy.New(cfg, eng, col, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("proxy.New: %v", err)
	}
	adminSrv, err := admin.New(eng, reg, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("admin.New: %v", err)
	}
	proxyTS := httptest.NewServer(proxySrv.Handler())
	t.Cleanup(proxyTS.Close)
	adminTS := httptest.NewServer(adminSrv.Handler())
	t.Cleanup(adminTS.Close)

	// Start an in-flight request.
	inFlightCode := make(chan int, 1)
	go func() {
		resp := doProxyPost(t, proxyTS.URL+"/v1/chat/completions", "k-admin", `{"model":"m-alpha"}`)
		_ = resp.Body.Close()
		inFlightCode <- resp.StatusCode
	}()
	<-started

	// Enable maintenance while the in-flight request is running.
	doAdminAPI(t, http.MethodPut, adminTS.URL+"/api/v1/maintenance", `{"reason":"swap model"}`)

	// Concurrent new request must receive 503 with X-Should-Retry: false.
	newResp := doProxyPost(t, proxyTS.URL+"/v1/chat/completions", "k-admin", `{"model":"m-alpha"}`)
	_ = newResp.Body.Close()
	if newResp.StatusCode != http.StatusServiceUnavailable || newResp.Header.Get("X-Should-Retry") != "false" {
		t.Fatalf(
			"new request during maintenance = %d (X-Should-Retry=%q), want 503 with false",
			newResp.StatusCode,
			newResp.Header.Get("X-Should-Retry"),
		)
	}

	// Release the in-flight request: it must finish cleanly with 200.
	close(release)
	if code := <-inFlightCode; code != http.StatusOK {
		t.Fatalf("in-flight request during maintenance = %d, want 200", code)
	}
}

func doGetText(t *testing.T, target string) string {
	t.Helper()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("new get: %v", err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get %s: %v", target, err)
	}
	defer func() { _ = resp.Body.Close() }()

	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", target, err)
	}

	return string(b)
}
