package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/api"
	portalapi "github.com/utkuozdemir/kapi/api/portal"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func newMultiPoolTestServers(t *testing.T) (*Server, *policy.Engine, config.Config) {
	t.Helper()
	cfg := config.Default()
	cfg.Pools = map[string]config.PoolConfig{
		"host_a": {Name: "Host A", MaxConcurrentRequests: 2},
		"host_b": {Name: "Host B", MaxConcurrentRequests: 4},
	}
	cfg.Upstreams = map[string]config.UpstreamConfig{
		"a_llm": {Name: "A LLM", URL: "http://127.0.0.1:8001", Pool: "host_a"},
		"b_llm": {Name: "B LLM", URL: "http://127.0.0.1:8002", Pool: "host_b"},
	}
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "k1"},
		"bob_cli":   {User: "bob", Key: "k2"},
	}
	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"a_llm/model-a", "b_llm/model-b"})
	require.NoError(t, eng.SetModelMemberEnabled("b_llm/model-b", false))
	srv, err := New(eng, nil, nil, nil)
	require.NoError(t, err)
	srv.SetMeta(Meta{Version: "test", Config: &cfg})

	return srv, eng, cfg
}

func TestMultiPoolAdminAndPortalAPI(t *testing.T) {
	srv, eng, cfg := newMultiPoolTestServers(t)
	h := srv.LocalHandler()

	// Unknown pool on DELETE /api/v1/requests -> 404.
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/requests?pool=ghost", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 unknown pool on cancel, got %d body=%s", rec.Code, rec.Body.String())
	}

	// ConfigSummary includes pools with real caps.
	cs := BuildConfigSummary(&cfg, &cfg)
	if len(cs.Pools) != 2 {
		t.Fatalf("expected 2 pools in ConfigSummary, got %+v", cs.Pools)
	}

	// Admin status includes Pools.
	rec = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/status", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 status, got %d body=%s", rec.Code, rec.Body.String())
	}
	var st api.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if len(st.Pools) != 2 {
		t.Fatalf("expected 2 pools in status, got %+v", st.Pools)
	}

	// Portal handler tests for Bob (member, only model-a enabled -> only host_a visible).
	bobCaller := PortalCaller{UserID: "bob", UserName: "Bob", ClientID: "bob_cli", Role: config.RoleMember}
	// Portal status filters Pools to visible host_a only.
	w := httptest.NewRecorder()
	srv.ServePortal(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/me/status", nil), bobCaller)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 me/status, got %d body=%s", w.Code, w.Body.String())
	}
	var ms portalapi.MemberStatus
	if err := json.Unmarshal(w.Body.Bytes(), &ms); err != nil {
		t.Fatalf("unmarshal member status: %v", err)
	}
	if len(ms.Pools) != 1 || ms.Pools[0].Id != "host_a" {
		t.Fatalf("expected only host_a in member pools, got %+v", ms.Pools)
	}

	// The access level belongs to one pool and hides the name of its user from bob.
	if err := eng.SetAccessLevel("host_a", "alice", policy.AccessLevelExclusive, 0); err != nil {
		t.Fatalf("SetAccessLevel: %v", err)
	}
	w = httptest.NewRecorder()
	srv.ServePortal(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/me/status", nil), bobCaller)
	ms = portalapi.MemberStatus{}
	if err := json.Unmarshal(w.Body.Bytes(), &ms); err != nil {
		t.Fatalf("unmarshal member status: %v", err)
	}
	g := ms.Pools[0]
	if g.Available || g.Access != portalapi.MemberPoolStatusAccessWaiting || g.AccessLevel != nil ||
		g.Holder != nil || g.AvailableAt == nil {
		t.Fatalf("unexpected pool during exclusive access: %+v", g)
	}
}

func TestAdminPortalPreviewEndpoint(t *testing.T) {
	cfg := config.Config{
		Upstreams: map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}},
		Policy:    config.PolicyConfig{MaxUserAPIKeys: 2},
		Users: map[string]config.UserConfig{
			"alice": {Name: "Alice", Role: config.RoleAdmin},
			"bob":   {Name: "Bob", Role: config.RoleMember},
		},
		Clients: map[string]config.ClientConfig{
			"a": {User: "alice", Key: "sk-a"},
			"b": {User: "bob", Key: "sk-b"},
		},
	}
	eng, err := policy.New(cfg, "", time.Now)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	srv, err := New(eng, nil, nil, nil)
	if err != nil {
		t.Fatalf("admin.New: %v", err)
	}
	srv.SetMeta(Meta{Config: &cfg, ProxyURL: "https://proxy.example/v1"})
	h := srv.LocalHandler()

	serve := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		return w
	}

	w := serve("/api/v1/users/bob/portal-preview")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 portal-preview, got %d body=%s", w.Code, w.Body.String())
	}
	var ms portalapi.MemberStatus
	if err := json.Unmarshal(w.Body.Bytes(), &ms); err != nil {
		t.Fatalf("unmarshal preview: %v", err)
	}
	if ms.MaxApiKeys != 2 {
		t.Fatalf("expected max_api_keys=2 from server preview, got %d", ms.MaxApiKeys)
	}
	if ms.ProxyUrl == nil || *ms.ProxyUrl != "https://proxy.example/v1" {
		t.Fatalf("expected proxy_url from server preview, got %v", ms.ProxyUrl)
	}

	if w = serve("/api/v1/users/missing/portal-preview"); w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown user preview, got %d", w.Code)
	}
}

func TestPortalPreviewUsesLatestExhaustedBudgetRecovery(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cfg := config.Config{
		Pools: map[string]config.PoolConfig{
			"host_a": {Name: "Host A"},
			"host_b": {Name: "Host B"},
		},
		Upstreams: map[string]config.UpstreamConfig{
			"a_llm": {Name: "A LLM", URL: "http://127.0.0.1:8001", Pool: "host_a"},
			"b_llm": {Name: "B LLM", URL: "http://127.0.0.1:8002", Pool: "host_b"},
		},
		Policy: config.PolicyConfig{
			Budgets: map[string]config.BudgetConfig{
				"short": {Window: 5 * time.Minute, MaxActiveTime: 30 * time.Second},
				"long":  {Window: 60 * time.Minute, MaxActiveTime: 30 * time.Second},
			},
		},
		Users: map[string]config.UserConfig{
			"bob": {Name: "Bob", Role: config.RoleMember},
		},
		Clients: map[string]config.ClientConfig{
			"b": {User: "bob", Key: "sk-b"},
		},
	}
	eng, err := policy.New(cfg, "", func() time.Time { return now })
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	eng.UpdateDiscoveredModels([]string{"a_llm/m1"})
	if err := eng.SetModelMemberEnabled("a_llm/m1", true); err != nil {
		t.Fatalf("SetModelMemberEnabled: %v", err)
	}
	eng.RecordBudgetUsage("bob", now.Add(-1*time.Minute), 40*time.Second)

	srv, err := New(eng, nil, nil, nil)
	if err != nil {
		t.Fatalf("admin.New: %v", err)
	}
	srv.SetMeta(Meta{Config: &cfg})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/users/bob/portal-preview", nil)
	w := httptest.NewRecorder()
	srv.LocalHandler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", w.Code, w.Body.String())
	}
	var ms portalapi.MemberStatus
	if err := json.Unmarshal(w.Body.Bytes(), &ms); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(ms.Pools) != 1 {
		t.Fatalf("expected 1 pool, got %+v", ms.Pools)
	}
	g := ms.Pools[0]
	if g.AvailableAt == nil {
		t.Fatalf("expected pool AvailableAt set for exhausted budgets")
	}
	wantLater := now.Add(60 * time.Minute)
	if !g.AvailableAt.Equal(wantLater) {
		t.Fatalf("expected latest recovery %s, got %s", wantLater, *g.AvailableAt)
	}
}

func TestMemberStatusLeavesOutHiddenPools(t *testing.T) {
	srv, eng, _ := newMultiPoolTestServers(t)
	// Alice (admin) runs a request on host_b, which bob cannot see.
	dec, lease := eng.Admit("alice", "alice_cli", "b_llm/model-b", func() {})
	require.True(t, dec.Allowed)
	defer lease.Release()
	st := srv.buildMemberStatus(PortalCaller{UserID: "bob", UserName: "Bob", ClientID: "bob_cli", Role: "member"})
	require.Len(t, st.Pools, 1)
	require.Equal(t, "host_a", st.Pools[0].Id)
	require.Zero(t, st.Pools[0].Concurrency.InFlight)
}
