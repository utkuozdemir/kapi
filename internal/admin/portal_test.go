package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	portalapi "github.com/utkuozdemir/kapi/api/portal"
	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
)

const (
	portalUpstreamKeyCanary = "canary-upstream-secret-key"
	portalUpstreamErrCanary = "canary-dial-tcp-10-0-0-99"
	portalAlicePauseCanary  = "canary-alice-pause-reason"
	portalAliceClientCanary = "alice_secret_cli"
	portalAdminOnlyModelID  = "mac/admin-only-model"
	portalMemberModelID     = "mac/member-model"
	portalTrustedHeaderName = "Tailscale-User-Login"
	portalBobIdentity       = "bob@example.com"
	portalAliceIdentity     = "alice@example.com"
	portalCarolIdentity     = "carol@example.com"
	portalInternalURLCanary = "http://127.0.0.1:8000"
)

type portalFixture struct {
	cfg       config.Config
	eng       *policy.Engine
	act       *activity.Store
	reg       *prometheus.Registry
	adminSrv  *admin.Server
	proxySrv  *proxy.Server
	adminH    http.Handler
	trustedH  http.Handler
	proxyH    http.Handler
	now       time.Time
	aliceEvID uint64
	bobEvID   uint64
}

func newPortalFixture(t *testing.T) *portalFixture {
	t.Helper()

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{
		"mac": {Name: "studio", Type: "omlx", URL: portalInternalURLCanary, APIKey: portalUpstreamKeyCanary},
	}
	cfg.DefaultUpstreams = []string{"mac"}
	cfg.TrustedHeader = portalTrustedHeaderName
	cfg.Policy.DefaultMemberAccess = config.MemberAccessDeny
	cfg.UI.DashboardURL = "https://grafana.internal.example/d/kapi"
	cfg.UI.ProxyURL = "https://kapi.example/v1"
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin, Identity: portalAliceIdentity},
		"bob":   {Name: "Bob", Role: config.RoleMember, Identity: portalBobIdentity},
		"carol": {Name: "Carol", Role: config.RoleMember, Identity: portalCarolIdentity},
	}
	cfg.Clients = map[string]config.ClientConfig{
		portalAliceClientCanary: {User: "alice", Key: "sk-alice"},
		"bob_cli":               {User: "bob", Key: "sk-bob"},
		"carol_cli":             {User: "carol", Key: "sk-carol"},
	}

	eng, err := policy.New(cfg, t.TempDir()+"/state.yaml", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModelsWithMeta([]policy.DiscoveredModel{
		{ID: portalMemberModelID, Kind: "chat"},
		{ID: portalAdminOnlyModelID, Kind: "chat"},
	})
	require.NoError(t, eng.SetModelMemberEnabled(portalMemberModelID, true))
	require.NoError(t, eng.SetModelMemberEnabled(portalAdminOnlyModelID, false))
	eng.RecordUpstreamHealth("mac", false, 0, portalUpstreamErrCanary)

	act := activity.NewStore(100, func() time.Time { return now })
	t.Cleanup(func() { _ = act.Close() })

	aliceEv := act.Record(activity.Record{
		At:           now.Add(-5 * time.Hour),
		Upstream:     "mac",
		Listener:     activity.ListenerTrustedProxy,
		UserID:       "alice",
		UserName:     "Alice",
		ClientID:     portalAliceClientCanary,
		Model:        portalAdminOnlyModelID,
		Endpoint:     "/v1/chat/completions",
		Kind:         activity.KindChat,
		Status:       http.StatusOK,
		Duration:     2 * time.Second,
		InputTokens:  500,
		OutputTokens: 100,
	})
	bobEv := act.Record(activity.Record{
		At:           now.Add(-1 * time.Hour),
		Upstream:     "mac",
		Listener:     activity.ListenerTrustedProxy,
		UserID:       "bob",
		UserName:     "Bob",
		ClientID:     "bob_cli",
		Model:        portalMemberModelID,
		Endpoint:     "/v1/chat/completions",
		Kind:         activity.KindChat,
		Status:       http.StatusOK,
		Duration:     time.Second,
		InputTokens:  200,
		OutputTokens: 50,
	})
	act.Record(activity.Record{
		At:       now.Add(-30 * time.Minute),
		Upstream: "mac",
		Listener: activity.ListenerTrustedProxy,
		UserID:   "carol",
		UserName: "Carol",
		ClientID: "carol_cli",
		Model:    portalMemberModelID,
		Endpoint: "/v1/chat/completions",
		Kind:     activity.KindChat,
		Status:   http.StatusServiceUnavailable,
		Denied:   true,
		Reason:   "exclusive",
	})
	act.Flush()

	reg := prometheus.NewRegistry()
	col := metrics.New(eng, reg)
	logger := slog.New(slog.DiscardHandler)

	adminSrv, err := admin.New(eng, reg, act, logger)
	require.NoError(t, err)
	adminSrv.SetMeta(admin.Meta{
		Version:      "test",
		DashboardURL: cfg.UI.DashboardURL,
		ProxyURL:     cfg.UI.ProxyURL,
		Config:       &cfg,
	})
	adminSrv.SetUIFS(fstest.MapFS{
		"index.html": {
			Data: []byte("<!doctype html><html><head><title>kapi</title></head><body>ok</body></html>"),
		},
		"assets/app-1234.js": {Data: []byte("console.log('ok')")},
		"dist/.keep":         {Data: []byte("")},
	})

	proxySrv, err := proxy.New(cfg, eng, col, act, logger)
	require.NoError(t, err)
	proxySrv.SetPortalHandler(func(w http.ResponseWriter, r *http.Request, id proxy.TrustedIdentity) {
		adminSrv.ServePortal(w, r, admin.PortalCaller{
			UserID:   id.UserID,
			UserName: id.UserName,
			ClientID: id.ClientID,
			Role:     id.Role,
		})
	})

	return &portalFixture{
		cfg:       cfg,
		eng:       eng,
		act:       act,
		reg:       reg,
		adminSrv:  adminSrv,
		proxySrv:  proxySrv,
		adminH:    adminSrv.LocalHandler(),
		trustedH:  proxySrv.TrustedHeaderHandler(),
		proxyH:    proxySrv.Handler(),
		now:       now,
		aliceEvID: aliceEv.ID,
		bobEvID:   bobEv.ID,
	}
}

// upstreamName returns the name which a model has on its upstream.
func upstreamName(modelID string) string {
	_, name := config.SplitModelID(modelID)

	return name
}

func doReq(
	h http.Handler, method, target, identity, body string, extraHeaders map[string]string,
) *httptest.ResponseRecorder {
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequestWithContext(context.Background(), method, target, rdr)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if identity != "" {
		req.Header.Set(portalTrustedHeaderName, identity)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

func TestPortalStructuralIsolation(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t)

	// Admin routes and /metrics must return 404 on trusted listener even for an admin caller.
	adminOnlyPaths := []string{
		"/api/v1/status",
		"/api/v1/config",
		"/api/v1/users",
		"/api/v1/models",
		"/api/v1/users/alice/access-level",
		"/api/v1/maintenance",
		"/api/v1/requests",
		"/api/v1/activity",
		"/api/v1/usage",
		"/metrics",
		"/users",
		"/models",
		"/settings",
	}
	for _, p := range adminOnlyPaths {
		rec := doReq(f.trustedH, http.MethodGet, p, portalAliceIdentity, "", nil)
		require.Equal(t, http.StatusNotFound, rec.Code, "path %s must not be exposed on trusted listener", p)
	}

	// Portal API routes must return 404 on the admin listener.
	for _, p := range []string{"/api/v1/me/status", "/api/v1/me/activity", "/api/v1/me/usage", "/api/v1/me/keys"} {
		rec := doReq(f.adminH, http.MethodGet, p, portalBobIdentity, "", nil)
		require.Equal(t, http.StatusNotFound, rec.Code, "path %s must not be exposed on admin listener", p)
	}

	// API-key proxy listener must never serve portal or admin routes even with valid key and identity header.
	proxyHeaders := map[string]string{"Authorization": "Bearer sk-bob"}
	for _, p := range []string{"/", "/connect", "/manifest.webmanifest", "/api/v1/me/status", "/api/v1/shared/usage", "/metrics"} {
		rec := doReq(f.proxyH, http.MethodGet, p, portalBobIdentity, "", proxyHeaders)
		require.Equal(t, http.StatusNotFound, rec.Code, "path %s must not be exposed on API-key proxy listener", p)
	}

	// Portal SPA injects kapi-scope meta tag and X-Frame-Options: DENY on trusted listener, not admin listener.
	for _, p := range []string{"/", "/connect"} {
		portalHTML := doReq(f.trustedH, http.MethodGet, p, portalBobIdentity, "", nil)
		require.Equal(t, http.StatusOK, portalHTML.Code, "path %s", p)
		require.Equal(t, "no-store", portalHTML.Header().Get("Cache-Control"), "path %s", p)
		require.Equal(t, "DENY", portalHTML.Header().Get("X-Frame-Options"), "path %s", p)
		require.Contains(t, portalHTML.Body.String(), `<meta name="kapi-scope" content="portal">`, "path %s", p)
	}

	// The install manifest and its icons are static UI assets on the portal listener.
	for _, p := range []string{"/manifest.webmanifest", "/static/icon-192.png", "/static/icon-512.png"} {
		rec := doReq(f.trustedH, http.MethodGet, p, portalBobIdentity, "", nil)
		require.Equal(t, http.StatusOK, rec.Code, "path %s", p)
		require.NotEmpty(t, rec.Body.Bytes(), "path %s", p)
	}

	// /api/v1/users/{user}/budgets/reset must never be exposed on the trusted listener.
	resetRec := doReq(f.trustedH, http.MethodPost, "/api/v1/users/bob/budgets/reset", portalAliceIdentity, "", nil)
	require.Equal(t, http.StatusNotFound, resetRec.Code)

	// Admin reset returns 204 for known user and 404 for unknown user.
	adminReset := doReq(f.adminH, http.MethodPost, "/api/v1/users/bob/budgets/reset", "", "", nil)
	require.Equal(t, http.StatusNoContent, adminReset.Code)
	missingReset := doReq(f.adminH, http.MethodPost, "/api/v1/users/missing/budgets/reset", "", "", nil)
	require.Equal(t, http.StatusNotFound, missingReset.Code)

	// The same for the enforcement of one budget.
	const sessionPath = "/api/v1/users/bob/budgets/session"
	enforceRec := doReq(f.trustedH, http.MethodPut, sessionPath, portalAliceIdentity, `{"enforced":false}`, nil)
	require.Equal(t, http.StatusNotFound, enforceRec.Code)
	require.Equal(t, http.StatusBadRequest, doReq(f.adminH, http.MethodPut, sessionPath, "", `{}`, nil).Code)
	require.Equal(t, http.StatusNotFound,
		doReq(f.adminH, http.MethodPut, "/api/v1/users/bob/budgets/missing", "", `{"enforced":false}`, nil).Code)

	// /openai/* without /v1/ must reach inference instead of the portal mux.
	openaiModels := doReq(f.trustedH, http.MethodGet, "/openai/models", portalBobIdentity, "", nil)
	require.NotEqual(t, http.StatusNotFound, openaiModels.Code)
	require.Equal(t, http.StatusBadGateway, openaiModels.Code)
	require.NotContains(t, openaiModels.Body.String(), portalInternalURLCanary)

	openaiChat := doReq(
		f.trustedH,
		http.MethodPost,
		"/openai/chat/completions",
		portalBobIdentity,
		`{"model":"member-model"}`,
		nil,
	)
	require.NotEqual(t, http.StatusNotFound, openaiChat.Code)

	for _, p := range []string{"/", "/connect"} {
		adminHTML := doReq(f.adminH, http.MethodGet, p, "", "", nil)
		require.Equal(t, http.StatusOK, adminHTML.Code, "path %s", p)
		require.NotContains(t, adminHTML.Body.String(), `kapi-scope`, "path %s", p)
	}
}

func TestPortalAuthAndCSRF(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t)

	// Missing identity header.
	rec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", "", "", nil)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	// Unrecognized identity on HTML paths.
	for _, p := range []string{"/", "/connect"} {
		htmlRec := doReq(f.trustedH, http.MethodGet, p, "stranger@example.com", "", nil)
		require.Equal(t, http.StatusUnauthorized, htmlRec.Code, "path %s", p)
		require.Equal(t, "no-store", htmlRec.Header().Get("Cache-Control"), "path %s", p)
	}

	// Multiple identity headers.
	multiReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/me/status", nil)
	multiReq.Header.Add(portalTrustedHeaderName, portalBobIdentity)
	multiReq.Header.Add(portalTrustedHeaderName, portalAliceIdentity)
	multiRec := httptest.NewRecorder()
	f.trustedH.ServeHTTP(multiRec, multiReq)
	require.Equal(t, http.StatusUnauthorized, multiRec.Code)

	// Cross-origin state-changing portal requests rejected with 403 JSON.
	csrfHeaders := map[string]string{"Sec-Fetch-Site": "cross-site"}
	postRec := doReq(
		f.trustedH,
		http.MethodPost,
		"/api/v1/me/keys",
		portalBobIdentity,
		`{"name":"laptop"}`,
		csrfHeaders,
	)
	require.Equal(t, http.StatusForbidden, postRec.Code)
	require.Equal(t, "application/json", postRec.Header().Get("Content-Type"))
	require.Contains(t, postRec.Body.String(), "cross-origin")

	delRec := doReq(f.trustedH, http.MethodDelete, "/api/v1/me/requests/1", portalBobIdentity, "", csrfHeaders)
	require.Equal(t, http.StatusForbidden, delRec.Code)

	// Auth rejection metrics incremented.
	mfs, err := f.reg.Gather()
	require.NoError(t, err)
	var rejected float64
	for _, mf := range mfs {
		if mf.GetName() == "kapi_auth_rejected_total" {
			for _, m := range mf.GetMetric() {
				rejected += m.GetCounter().GetValue()
			}
		}
	}
	require.GreaterOrEqual(t, rejected, 3.0)
}

func TestPortalIsolationAndZeroLeaks(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t)
	// Attach runtime telemetry including an admin-only loaded model and aggregate memory.
	// Bob sees the memory in use, but nothing says that a part of it belongs to a model which he may not use.
	portalUsed := int64(81 << 30)
	portalLimit := int64(112 << 30)
	portalModel := int64(20 << 30)
	f.eng.RecordUpstreamRuntime("mac", policy.UpstreamRuntime{
		MemoryUsedBytes:  &portalUsed,
		MemoryLimitBytes: &portalLimit,
		Models: map[string]policy.ModelRuntime{
			upstreamName(portalMemberModelID):    {State: policy.ModelStateLoaded, MemoryBytes: &portalModel},
			upstreamName(portalAdminOnlyModelID): {State: policy.ModelStateLoaded},
		},
	})
	// Put an active request in flight for Alice before pausing her so Bob sees her name in active_users
	// without seeing her request details or her pause reason canary.
	dec, lease := f.eng.Admit("alice", portalAliceClientCanary, portalAdminOnlyModelID, func() {})
	require.True(t, dec.Allowed)
	t.Cleanup(lease.Release)
	require.NoError(t, f.eng.SetUserPauseWithReason("alice", time.Hour, "1h", portalAlicePauseCanary))

	// Check /me/status for Bob.
	stRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, stRec.Code)
	require.Equal(t, "no-store", stRec.Header().Get("Cache-Control"))
	body := stRec.Body.String()
	for _, canary := range []string{
		portalUpstreamKeyCanary,
		portalInternalURLCanary,
		portalUpstreamErrCanary,
		portalAlicePauseCanary,
		portalAliceClientCanary,
		f.cfg.UI.DashboardURL,
		f.cfg.UI.ProxyURL,
	} {
		require.NotContains(t, body, canary, "leaked canary %q in /me/status", canary)
	}

	var st portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(stRec.Body.Bytes(), &st))
	require.Equal(t, "bob", st.Me.Id)
	require.Empty(t, st.Requests)
	require.Equal(t, []string{"User #1"}, st.ActiveUsers)
	require.Len(t, st.Models, 1, "a member does not see models which they cannot use")
	memberModel := st.Models[0]
	require.Equal(t, portalMemberModelID, memberModel.Id)
	require.Nil(t, memberModel.AdminOnly)
	require.NotNil(t, memberModel.Runtime)
	require.Equal(t, portalapi.Loaded, memberModel.Runtime.State)
	require.Equal(t, portalModel, *memberModel.Runtime.MemoryBytes)
	require.Equal(t, portalapi.MemberUpstreamRuntime{
		MemoryUsedBytes: portalUsed, MemoryLimitBytes: &portalLimit,
	}, *st.Upstreams[0].Runtime)
	require.NotContains(t, body, upstreamName(portalAdminOnlyModelID))
	require.Equal(t, 1, st.Upstreams[0].ModelCount)

	// Admin caller sees both models, with admin_only set only on the model turned off for members.
	adminStRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalAliceIdentity, "", nil)
	require.Equal(t, http.StatusOK, adminStRec.Code)
	var adminSt portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(adminStRec.Body.Bytes(), &adminSt))
	require.Len(t, adminSt.Models, 2)
	adminByID := make(map[string]portalapi.MemberModel, len(adminSt.Models))
	for _, m := range adminSt.Models {
		adminByID[m.Id] = m
	}
	require.Nil(t, adminByID[portalMemberModelID].AdminOnly)
	require.NotNil(t, adminByID[portalAdminOnlyModelID].AdminOnly)
	require.True(t, *adminByID[portalAdminOnlyModelID].AdminOnly)

	// /me/activity is strictly scoped to Bob.
	actRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/activity", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, actRec.Code)
	var page portalapi.ActivityPage
	require.NoError(t, json.Unmarshal(actRec.Body.Bytes(), &page))
	require.Equal(t, 1, page.Total)
	require.Equal(t, 0, page.Denied)
	require.Equal(t, 0, page.Capacity)
	require.Len(t, page.Events, 1)
	require.Equal(t, "bob", page.Events[0].User)
	require.NotNil(t, page.OldestAt)
	require.Equal(t, f.now.Add(-time.Hour), *page.OldestAt)

	// Bob cannot read Alice's event by ID.
	otherEv := doReq(
		f.trustedH,
		http.MethodGet,
		"/api/v1/me/activity/"+strconv.FormatUint(f.aliceEvID, 10),
		portalBobIdentity,
		"",
		nil,
	)
	require.Equal(t, http.StatusNotFound, otherEv.Code)

	// Bob can read his own event by ID.
	ownEv := doReq(
		f.trustedH,
		http.MethodGet,
		"/api/v1/me/activity/"+strconv.FormatUint(f.bobEvID, 10),
		portalBobIdentity,
		"",
		nil,
	)
	require.Equal(t, http.StatusOK, ownEv.Code)

	// Unknown ?user= parameter rejected with 400 on every portal endpoint.
	for _, p := range []string{
		"/api/v1/me/activity?user=alice",
		"/api/v1/me/usage?user=alice",
		"/api/v1/shared/usage?user=alice",
	} {
		rec := doReq(f.trustedH, http.MethodGet, p, portalBobIdentity, "", nil)
		require.Equal(t, http.StatusBadRequest, rec.Code, "expected 400 for %s", p)
	}

	// /shared/usage populates self strictly for Bob and omits denied-only Carol.
	sharedRec := doReq(f.trustedH, http.MethodGet, "/api/v1/shared/usage?range=7d", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, sharedRec.Code)
	require.NotContains(t, sharedRec.Body.String(), "carol")
	require.NotContains(t, sharedRec.Body.String(), portalAliceClientCanary)
	require.NotContains(t, sharedRec.Body.String(), portalAlicePauseCanary)

	var shared portalapi.SharedUsageReport
	require.NoError(t, json.Unmarshal(sharedRec.Body.Bytes(), &shared))
	require.Equal(t, "no-store", sharedRec.Header().Get("Cache-Control"))
	require.NotNil(t, shared.Self)
	require.Equal(t, "bob", shared.Self.User)
	// Server aggregates must match visible models only (no subtraction leak of admin-only model).
	require.Equal(t, int64(1), shared.Everyone.Requests)
	require.Equal(t, int64(250), shared.Everyone.TotalTokens)
	require.Equal(t, 1, shared.Everyone.ActiveModels)
	require.Len(t, shared.Models, 1)
	require.Equal(t, portalMemberModelID, shared.Models[0].Model)
	require.Len(t, shared.Leaderboard, 1)
	require.Equal(t, "bob", shared.Leaderboard[0].User)
}

func TestAdminSharedUsagePreviewHidesAdminOnlyModels(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t)

	rec := doReq(f.adminH, http.MethodGet, "/api/v1/shared/usage?range=24h&user=bob", "", "", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NotContains(t, rec.Body.String(), portalAdminOnlyModelID)
}

func TestPortalCancelMyRequestAndLiveStreamProgress(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t)

	aliceCanceled := false
	bobCanceled := false
	decA, leaseA := f.eng.Admit("alice", portalAliceClientCanary, portalMemberModelID, func() { aliceCanceled = true })
	require.True(t, decA.Allowed)
	t.Cleanup(leaseA.Release)

	decB, leaseB := f.eng.Admit("bob", "bob_cli", portalMemberModelID, func() { bobCanceled = true })
	require.True(t, decB.Allowed)
	t.Cleanup(leaseB.Release)

	firstTok := f.now.Add(250 * time.Millisecond)
	leaseB.UpdateStreamProgress(firstTok, 84)

	stRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, stRec.Code)
	var st portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(stRec.Body.Bytes(), &st))
	require.Len(t, st.Requests, 1)
	require.NotNil(t, st.Requests[0].FirstTokenAt)
	require.NotNil(t, st.Requests[0].StreamedTokens)
	require.Equal(t, int64(84), *st.Requests[0].StreamedTokens)
	require.NotNil(t, st.Pools[0].Concurrency.Streaming)
	require.Equal(t, 1, *st.Pools[0].Concurrency.Streaming)
	require.NotNil(t, st.Pools[0].Concurrency.StreamedTokens)
	require.Equal(t, int64(84), *st.Pools[0].Concurrency.StreamedTokens)

	// Find Alice's request ID via engine snapshot and confirm Bob cannot cancel it.
	snap := f.eng.Snapshot()
	var aliceReqID, bobReqID uint64
	for _, r := range snap.ActiveRequestList {
		if r.UserID == "alice" {
			aliceReqID = r.ID
		}
		if r.UserID == "bob" {
			bobReqID = r.ID
		}
	}
	require.NotZero(t, aliceReqID)
	require.NotZero(t, bobReqID)

	rec := doReq(
		f.trustedH,
		http.MethodDelete,
		fmt.Sprintf("/api/v1/me/requests/%d", aliceReqID),
		portalBobIdentity,
		"",
		nil,
	)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.False(t, aliceCanceled)

	rec = doReq(
		f.trustedH,
		http.MethodDelete,
		fmt.Sprintf("/api/v1/me/requests/%d", bobReqID),
		portalBobIdentity,
		"",
		nil,
	)
	require.Equal(t, http.StatusNoContent, rec.Code)
	require.True(t, bobCanceled)
}

func TestPortalUsageFiltersAndSharedSelfEnrichment(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t)

	f.act.Record(activity.Record{
		At:              f.now.Add(-2 * time.Hour),
		Upstream:        "mac",
		UserID:          "alice",
		UserName:        "Alice",
		ClientID:        portalAliceClientCanary,
		Model:           portalMemberModelID,
		Endpoint:        "/v1/chat/completions",
		Kind:            activity.KindChat,
		Stream:          true,
		Status:          200,
		Duration:        4 * time.Second,
		TTFT:            200 * time.Millisecond,
		DecodeSeconds:   3.8,
		HasUsage:        true,
		InputTokens:     1000,
		CacheReadTokens: 200,
		OutputTokens:    190,
	})
	f.act.Record(activity.Record{
		At:              f.now.Add(-1 * time.Hour),
		Upstream:        "mac",
		UserID:          "bob",
		UserName:        "Bob",
		ClientID:        "bob_cli",
		Model:           portalMemberModelID,
		Endpoint:        "/v1/messages",
		Kind:            activity.KindChat,
		Stream:          true,
		Status:          200,
		Duration:        2 * time.Second,
		TTFT:            150 * time.Millisecond,
		DecodeSeconds:   1.85,
		HasUsage:        true,
		InputTokens:     500,
		CacheReadTokens: 250,
		OutputTokens:    90,
	})
	f.act.Flush()

	// Filtered personal usage respects client, endpoint, stream, and tz_offset_minutes.
	rec := doReq(
		f.trustedH,
		http.MethodGet,
		"/api/v1/me/usage?range=24h&group_by=endpoint&client=bob_cli&endpoint=/v1/messages&stream=true&tz_offset_minutes=60",
		portalBobIdentity,
		"",
		nil,
	)
	require.Equal(t, http.StatusOK, rec.Code)
	var uRep portalapi.UsageReport
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &uRep))
	require.Equal(t, int64(1), uRep.Summary.Requests)
	require.NotNil(t, uRep.Heatmap)
	require.Len(t, *uRep.Heatmap, 168)

	// Shared usage includes aligned self timeseries, rank, peer count, and 168-cell heatmap.
	rec = doReq(
		f.trustedH,
		http.MethodGet,
		"/api/v1/shared/usage?range=24h&tz_offset_minutes=60",
		portalBobIdentity,
		"",
		nil,
	)
	require.Equal(t, http.StatusOK, rec.Code)
	var sRep portalapi.SharedUsageReport
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sRep))
	require.NotNil(t, sRep.Heatmap)
	require.Len(t, *sRep.Heatmap, 168)
	require.NotNil(t, sRep.Self)
	require.NotNil(t, sRep.Self.Rank)
	require.Equal(t, 2, *sRep.Self.Rank)
	require.NotNil(t, sRep.Self.PeerCount)
	require.Equal(t, 2, *sRep.Self.PeerCount)
	require.NotNil(t, sRep.Self.Timeseries)
	require.Len(t, sRep.Self.Timeseries.Tokens, len(sRep.Timeseries.Timestamps))
}

func FuzzPortalEndpoints(f *testing.F) {
	f.Add(http.MethodGet, "/api/v1/me/status", portalBobIdentity, "")
	f.Add(http.MethodGet, "/api/v1/me/activity?limit=10", portalBobIdentity, "")
	f.Add(http.MethodGet, "/api/v1/me/activity?user=alice", portalBobIdentity, "")
	f.Add(http.MethodGet, "/api/v1/me/activity/1", portalBobIdentity, "")
	f.Add(http.MethodGet, "/api/v1/me/usage?range=7d&group_by=model", portalBobIdentity, "")
	f.Add(http.MethodGet, "/api/v1/shared/usage?range=24h", portalBobIdentity, "")
	f.Add(http.MethodPost, "/api/v1/me/keys", portalBobIdentity, `{"name":"laptop"}`)
	f.Add(http.MethodDelete, "/api/v1/me/requests/1", portalBobIdentity, "")
	f.Add(http.MethodGet, "/api/v1/config", portalAliceIdentity, "")
	f.Add(http.MethodGet, "/metrics", portalAliceIdentity, "")
	f.Add(http.MethodGet, "/manifest.webmanifest", portalBobIdentity, "")
	f.Add(http.MethodGet, "/static/icon-192.png", portalBobIdentity, "")
	f.Add(http.MethodGet, "/static/icon-512.png", portalBobIdentity, "")

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{
		"mac": {URL: portalInternalURLCanary, APIKey: portalUpstreamKeyCanary},
	}
	cfg.DefaultUpstreams = []string{"mac"}
	cfg.TrustedHeader = portalTrustedHeaderName
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin, Identity: portalAliceIdentity},
		"bob":   {Name: "Bob", Role: config.RoleMember, Identity: portalBobIdentity},
	}
	cfg.Clients = map[string]config.ClientConfig{
		portalAliceClientCanary: {User: "alice", Key: "sk-a"},
		"bob_cli":               {User: "bob", Key: "sk-b"},
	}
	eng, err := policy.New(cfg, "", func() time.Time { return now })
	if err != nil {
		f.Fatal(err)
	}
	eng.UpdateDiscoveredModels([]string{portalMemberModelID, portalAdminOnlyModelID})
	_ = eng.SetModelMemberEnabled(portalMemberModelID, true)
	_ = eng.SetUserPauseWithReason("alice", time.Hour, "1h", portalAlicePauseCanary)

	act := activity.NewStore(50, func() time.Time { return now })
	f.Cleanup(func() { _ = act.Close() })
	act.Record(activity.Record{
		At:       now.Add(-time.Hour),
		UserID:   "alice",
		UserName: "Alice",
		ClientID: portalAliceClientCanary,
		Model:    portalAdminOnlyModelID,
		Status:   http.StatusOK,
	})
	act.Flush()

	logger := slog.New(slog.DiscardHandler)
	adminSrv, err := admin.New(eng, prometheus.NewRegistry(), act, logger)
	if err != nil {
		f.Fatal(err)
	}
	adminSrv.SetMeta(admin.Meta{Config: &cfg})
	proxySrv, err := proxy.New(cfg, eng, nil, act, logger)
	if err != nil {
		f.Fatal(err)
	}
	proxySrv.SetPortalHandler(func(w http.ResponseWriter, r *http.Request, id proxy.TrustedIdentity) {
		adminSrv.ServePortal(w, r, admin.PortalCaller{
			UserID:   id.UserID,
			UserName: id.UserName,
			ClientID: id.ClientID,
			Role:     id.Role,
		})
	})
	handler := proxySrv.TrustedHeaderHandler()

	// Fuzz seed for new portal endpoints.
	f.Add(http.MethodDelete, "/api/v1/me/requests/1", portalBobIdentity, "")
	f.Add(http.MethodGet, "/api/v1/me/usage?range=6h&group_by=endpoint&tz_offset_minutes=60", portalBobIdentity, "")
	f.Add(http.MethodGet, "/api/v1/shared/usage?range=7d&tz_offset_minutes=60", portalBobIdentity, "")

	f.Fuzz(func(t *testing.T, method, target, identity, body string) {
		if !strings.HasPrefix(target, "/") || strings.ContainsAny(target, "\r\n ") {
			return
		}
		if method == "" || strings.ContainsAny(method, "\r\n ") {
			return
		}
		if strings.ContainsAny(identity, "\r\n") {
			return
		}
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, reqErr := http.NewRequestWithContext(context.Background(), method, target, rdr)
		if reqErr != nil {
			return
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if identity != "" {
			req.Header.Set(portalTrustedHeaderName, identity)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		resp := rec.Body.String()
		for _, canary := range []string{
			portalUpstreamKeyCanary,
			portalInternalURLCanary,
			portalAlicePauseCanary,
		} {
			require.NotContains(t, resp, canary)
		}
		if strings.EqualFold(strings.TrimSpace(identity), portalBobIdentity) {
			require.NotContains(t, resp, portalAliceClientCanary)
			if !strings.HasPrefix(target, "/api/v1/me/status") {
				require.NotContains(t, resp, portalAdminOnlyModelID)
			}
		}
	})
}

func TestPortalModelMetadataAndPrivacy(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t)

	// Disabled model must not leak live residency via runtime-derived context_window.
	f.eng.RecordUpstreamRuntime("mac", policy.UpstreamRuntime{
		Models: map[string]policy.ModelRuntime{
			upstreamName(portalMemberModelID):    {State: policy.ModelStateLoaded, ContextWindow: 4096},
			upstreamName(portalAdminOnlyModelID): {State: policy.ModelStateUnloaded, ContextWindow: 8192},
		},
	})
	beforeRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, beforeRec.Code)
	var beforeSt portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(beforeRec.Body.Bytes(), &beforeSt))
	var beforeDisabled portalapi.MemberModel
	for _, m := range beforeSt.Models {
		if m.Id == portalMemberModelID {
			require.NotNil(t, m.ContextWindow)
			require.Equal(t, 4096, *m.ContextWindow)
		}
		if m.Id == portalAdminOnlyModelID {
			beforeDisabled = m
		}
	}
	require.Nil(t, beforeDisabled.ContextWindow)

	f.eng.RecordUpstreamRuntime("mac", policy.UpstreamRuntime{
		Models: map[string]policy.ModelRuntime{
			upstreamName(portalMemberModelID):    {State: policy.ModelStateLoaded, ContextWindow: 4096},
			upstreamName(portalAdminOnlyModelID): {State: policy.ModelStateLoaded, ContextWindow: 2048},
		},
	})
	afterRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, afterRec.Code)
	var afterSt portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(afterRec.Body.Bytes(), &afterSt))
	var afterDisabled portalapi.MemberModel
	for _, m := range afterSt.Models {
		if m.Id == portalAdminOnlyModelID {
			afterDisabled = m
		}
	}
	require.Equal(t, beforeDisabled, afterDisabled)

	// Discovered capabilities appear in portal status and preserve explicit config false overrides.
	require.NoError(t, f.eng.SetModelDetails(portalMemberModelID, config.ModelConfig{
		Capabilities: config.ModelCapabilities{Vision: new(false)},
	}))
	f.eng.UpdateDiscoveredModelsWithMeta([]policy.DiscoveredModel{
		{
			ID:           portalMemberModelID,
			Kind:         "chat",
			Capabilities: config.ModelCapabilities{Vision: new(true), Tools: new(true)},
		},
		{
			ID:           portalAdminOnlyModelID,
			Kind:         "chat",
			Capabilities: config.ModelCapabilities{Vision: new(true)},
		},
	})
	capRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, capRec.Code)
	var capSt portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(capRec.Body.Bytes(), &capSt))
	for _, m := range capSt.Models {
		if m.Id != portalMemberModelID {
			continue
		}
		require.NotNil(t, m.Capabilities)
		require.NotNil(t, m.Capabilities.Vision)
		require.False(t, *m.Capabilities.Vision)
		require.NotNil(t, m.Capabilities.Tools)
		require.True(t, *m.Capabilities.Tools)
		return
	}
	t.Fatalf("model %s is not in the status", portalMemberModelID)
}

func TestPortalHidesUserWithExclusiveAccessFromMembers(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t)
	require.NoError(t, f.eng.SetAccessLevel("mac", "alice", policy.AccessLevelExclusive, 0))

	for _, reason := range []string{"exclusive", "auto_reserve", "reservation"} {
		f.act.Record(activity.Record{
			At:           time.Now().UTC(),
			Upstream:     "mac",
			Listener:     "trusted_proxy",
			UserID:       "bob",
			UserName:     "Bob",
			ClientID:     "bob_trusted",
			Model:        portalMemberModelID,
			Endpoint:     "/v1/chat/completions",
			Kind:         activity.KindChat,
			Status:       http.StatusServiceUnavailable,
			Denied:       true,
			Reason:       reason,
			ReasonDetail: "Server is used by Alice",
		})
	}
	f.act.Flush()

	statusRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, statusRec.Code)
	require.NotContains(t, statusRec.Body.String(), "Alice")

	var bobSt portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(statusRec.Body.Bytes(), &bobSt))
	require.Equal(t, portalapi.MemberPoolStatusAccessWaiting, bobSt.Pools[0].Access)
	require.Nil(t, bobSt.Pools[0].AccessLevel)

	actRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/activity", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, actRec.Code)
	require.NotContains(t, actRec.Body.String(), "Alice")

	adminRec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalAliceIdentity, "", nil)
	require.Equal(t, http.StatusOK, adminRec.Code)
	var aliceSt portalapi.MemberStatus
	require.NoError(t, json.Unmarshal(adminRec.Body.Bytes(), &aliceSt))
	require.Equal(t, portalapi.MemberAccessLevelLevelExclusive, aliceSt.Pools[0].AccessLevel.Level)
	require.NotNil(t, aliceSt.Pools[0].AccessLevel.Until)
}

func TestPortalSharedUsageAnonymizesPeers(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t)
	now := f.now
	f.act.Record(activity.Record{
		At:              now.Add(-10 * time.Minute),
		Upstream:        "mac",
		Listener:        "trusted_proxy",
		UserID:          "alice",
		UserName:        "Alice",
		ClientID:        "alice_trusted",
		Model:           portalMemberModelID,
		Endpoint:        "/v1/chat/completions",
		Kind:            activity.KindChat,
		Status:          http.StatusOK,
		HasUsage:        true,
		InputTokens:     400,
		CacheReadTokens: 200,
		OutputTokens:    100,
		Duration:        2 * time.Second,
	})
	f.act.Flush()

	rec := doReq(f.trustedH, http.MethodGet, "/api/v1/shared/usage?range=7d", portalBobIdentity, "", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.NotContains(t, body, "Alice")
	require.NotContains(t, body, "alice")
	require.NotContains(t, body, portalAdminOnlyModelID)

	var rep portalapi.SharedUsageReport
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &rep))
	require.Len(t, rep.Leaderboard, 2)

	var sawBob, sawAnonAlice bool
	for _, entry := range rep.Leaderboard {
		if entry.IsSelf != nil && *entry.IsSelf {
			require.Equal(t, "bob", entry.User)
			sawBob = true
		} else {
			require.True(t, strings.HasPrefix(entry.User, "peer_"))
			require.True(t, strings.HasPrefix(entry.UserName, "User #"))
			require.NotNil(t, entry.CacheHitRate)
			require.NotNil(t, entry.FavoriteModel)
			require.Equal(t, portalMemberModelID, *entry.FavoriteModel)
			sawAnonAlice = true
		}
	}
	require.True(t, sawBob)
	require.True(t, sawAnonAlice)
}

func TestPortalShowsOnlyOwnWaitingRequests(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t)
	require.NoError(t, f.eng.SetPoolCapacity("mac", 1, new(time.Minute)))
	_, lease := f.eng.Admit("alice", portalAliceClientCanary, portalMemberModelID, func() {})
	defer lease.Release()

	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	denied := make(chan policy.Decision, 1)
	for _, user := range []string{"bob", "carol"} {
		wg.Go(func() {
			dec, _ := f.eng.AdmitWait(ctx, user, user+"_cli", portalMemberModelID, func() {}, policy.AdmitOptions{})
			if user == "bob" {
				denied <- dec
			}
		})
	}
	require.Eventually(
		t,
		func() bool { return len(f.eng.Snapshot().QueuedRequests) == 2 },
		time.Second,
		time.Millisecond,
	)

	queueOf := func(identity string) *[]portalapi.MemberQueuedRequest {
		rec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", identity, "", nil)
		require.Equal(t, http.StatusOK, rec.Code)
		var st portalapi.MemberStatus
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &st))

		return st.Queue
	}
	require.Nil(t, queueOf(portalAliceIdentity))
	queue := *queueOf(portalBobIdentity)
	require.Len(t, queue, 1)
	require.Equal(t, "bob_cli", queue[0].Client)
	require.Equal(t, portalapi.MemberQueuedRequestReason("slot"), queue[0].Reason)

	path := fmt.Sprintf("/api/v1/me/requests/%d", queue[0].Id)
	require.Equal(t, http.StatusNotFound, doReq(f.trustedH, http.MethodDelete, path, portalCarolIdentity, "", nil).Code)
	require.Equal(t, http.StatusNoContent, doReq(f.trustedH, http.MethodDelete, path, portalBobIdentity, "", nil).Code)
	require.Equal(t, "request_canceled", (<-denied).Reason)
}

func TestPortalTellsWhyARequestWaitsWithoutNames(t *testing.T) {
	t.Parallel()

	const otherModel = "mac/other-model-canary"
	f := newPortalFixture(t)
	require.NoError(t, f.eng.SetPoolCapacity("mac", 0, new(time.Minute)))
	limit := int64(100)
	f.eng.UpdateDiscoveredModels([]string{portalMemberModelID, otherModel})
	_, memberModel, _ := strings.Cut(portalMemberModelID, "/")
	f.eng.RecordUpstreamRuntime("mac", policy.UpstreamRuntime{
		MemoryLimitBytes: &limit,
		Models: map[string]policy.ModelRuntime{
			memberModel:          {SizeBytes: new(int64(60))},
			"other-model-canary": {SizeBytes: new(int64(60))},
		},
	})
	require.NoError(t, f.eng.SetAccessLevel("mac", "alice", policy.AccessLevelHigh, time.Hour))
	dec, lease := f.eng.Admit("alice", portalAliceClientCanary, otherModel, func() {})
	require.True(t, dec.Allowed, dec.Message)

	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wg.Go(func() {
		_, _ = f.eng.AdmitWait(ctx, "bob", "bob_cli", portalMemberModelID, func() {}, policy.AdmitOptions{})
	})
	require.Eventually(
		t,
		func() bool { return len(f.eng.Snapshot().QueuedRequests) == 1 },
		time.Second,
		time.Millisecond,
	)

	check := func(want portalapi.MemberQueuedRequestBlockedBy) {
		t.Helper()
		rec := doReq(f.trustedH, http.MethodGet, "/api/v1/me/status", portalBobIdentity, "", nil)
		require.Equal(t, http.StatusOK, rec.Code)
		var st portalapi.MemberStatus
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &st))
		require.NotNil(t, st.Queue)
		require.Equal(t, want, *(*st.Queue)[0].BlockedBy)
		var raw struct {
			Queue json.RawMessage `json:"queue"` // with fields which the type does not know
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &raw))
		require.NotContains(t, strings.ToLower(string(raw.Queue)), "alice")
		require.NotContains(t, rec.Body.String(), "other-model-canary")
	}
	check(portalapi.Running)
	lease.Release()
	check(portalapi.Kept)
}

func TestViewAsClientOfProvisionedUser(t *testing.T) {
	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:1"}}
	cfg.DefaultUpstreams = []string{"mac"}
	cfg.TrustedProxyListen = "127.0.0.1:8081"
	cfg.TrustedHeader = portalTrustedHeaderName
	cfg.TrustedAutoProvision = config.TrustedAutoProvisionAllow
	cfg.Policy.MaxUserAPIKeys = 2
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin, Identity: "alice@example.com"},
	}
	eng, err := policy.New(cfg, t.TempDir()+"/state.yaml", time.Now)
	require.NoError(t, err)
	log := slog.New(slog.NewTextHandler(t.Output(), nil))
	as, err := admin.New(eng, nil, nil, log)
	require.NoError(t, err)
	as.SetMeta(admin.Meta{Config: &cfg})
	ps, err := proxy.New(cfg, eng, nil, nil, log)
	require.NoError(t, err)
	ps.SetPortalHandler(func(w http.ResponseWriter, r *http.Request, id proxy.TrustedIdentity) {
		as.ServePortal(
			w,
			r,
			admin.PortalCaller{UserID: id.UserID, UserName: id.UserName, ClientID: id.ClientID, Role: id.Role},
		)
	})
	h := ps.TrustedHeaderHandler()
	doReq(h, http.MethodGet, "/", "dave@example.com", "", nil)
	rec := doReq(h, http.MethodPost, "/api/v1/me/keys", "dave@example.com", `{"name":"laptop"}`, nil)
	t.Log(rec.Code, rec.Body.String())
	me := jsonOf(t, h, "/api/v1/me/status", "dave@example.com")["me"].(map[string]any)
	pv := jsonOf(t, as.LocalHandler(), "/api/v1/users/"+me["id"].(string)+"/portal/me/status", "")["me"].(map[string]any)
	require.Equal(t, me["client"], pv["client"])
}

// "View as" shows an admin exactly what the user sees, and cannot change anything.
func TestViewAsIsThePortalOfTheUser(t *testing.T) {
	t.Parallel()

	f := newPortalFixture(t)
	used := int64(81 << 30)
	f.eng.RecordUpstreamRuntime("mac", policy.UpstreamRuntime{MemoryUsedBytes: &used})
	dec, lease := f.eng.Admit("bob", "bob_cli", portalMemberModelID, func() {})
	require.True(t, dec.Allowed)
	t.Cleanup(lease.Release)

	doc, err := openapi3.NewLoader().LoadFromData(portalapi.Spec)
	require.NoError(t, err)
	var paths []string
	for path, item := range doc.Paths.Map() {
		if item.Get != nil {
			paths = append(paths, path)
		}
	}
	require.Contains(t, paths, "/me/status")
	paths = append(
		paths,
		"/me/activity?limit=1&result=denied",
		"/me/activity?limit=x",
		"/me/unknown",
		"/status",
		"/config",
	)

	for user, identity := range map[string]string{
		"alice": portalAliceIdentity, "bob": portalBobIdentity, "carol": portalCarolIdentity,
	} {
		for _, path := range paths {
			for _, id := range []uint64{f.aliceEvID, f.bobEvID} {
				path := strings.ReplaceAll(path, "{id}", strconv.FormatUint(id, 10))
				want := doReq(f.trustedH, http.MethodGet, "/api/v1"+path, identity, "", nil)
				got := doReq(f.adminH, http.MethodGet, "/api/v1/users/"+user+"/portal"+path, "", "", nil)
				require.Equal(t, want.Code, got.Code, user+path)
				require.Equal(t, want.Body.String(), got.Body.String(), user+path)
				require.Equal(t, want.Header(), got.Header(), user+path)
			}
		}
	}

	f.eng.RecordUpstreamRuntime("mac", policy.UpstreamRuntime{Error: portalUpstreamErrCanary})
	for _, user := range []string{"alice", "bob"} {
		rec := doReq(f.adminH, http.MethodGet, "/api/v1/users/"+user+"/portal/me/status", "", "", nil)
		require.NotContains(t, rec.Body.String(), portalUpstreamErrCanary)
	}

	request := strconv.FormatUint(f.eng.Snapshot().ActiveRequestList[0].ID, 10)
	for _, change := range [][2]string{
		{http.MethodPost, "/me/keys"},
		{http.MethodDelete, "/me/keys/bob_cli"},
		{http.MethodDelete, "/me/requests/" + request},
	} {
		body := ""
		if change[0] == http.MethodPost {
			body = `{"name":"laptop"}`
		}
		rec := doReq(f.adminH, change[0], "/api/v1/users/bob/portal"+change[1], "", body, nil)
		require.GreaterOrEqual(t, rec.Code, 400, change)
	}
	require.Len(t, f.eng.Snapshot().ActiveRequestList, 1)
	require.Equal(t, http.StatusNotFound,
		doReq(f.adminH, http.MethodGet, "/api/v1/users/nobody/portal/me/status", "", "", nil).Code)
}

func jsonOf(t *testing.T, h http.Handler, path, ident string) map[string]any {
	t.Helper()
	rec := doReq(h, http.MethodGet, path, ident, "", nil)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	var m map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &m))
	return m
}
