package proxy_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
)

func TestTrustedHeaderAutoProvisionRoutesAndStripping(t *testing.T) {
	type seenHeaders struct {
		ident string
		name  string
	}
	seenCh := make(chan seenHeaders, 4)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenCh <- seenHeaders{
			ident: r.Header.Get("Tailscale-User-Login"),
			name:  r.Header.Get("Tailscale-User-Name"),
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(
			[]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`),
		)
	}))
	t.Cleanup(up.Close)

	cfg := config.Default()
	cfg.TrustedProxyListen = "127.0.0.1:8081"
	cfg.TrustedHeader = "Tailscale-User-Login"
	cfg.TrustedNameHeader = "Tailscale-User-Name"
	cfg.TrustedAutoProvision = config.TrustedAutoProvisionAllow
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: up.URL})
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin, Identity: "alice@example.com"},
	}

	stateFile := filepath.Join(t.TempDir(), "state.yaml")
	eng, err := policy.New(cfg, stateFile, time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})
	col := metrics.New(eng, prometheus.NewRegistry())
	srv, err := proxy.New(cfg, eng, col, nil, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	portalCalled := false
	srv.SetPortalHandler(func(w http.ResponseWriter, _ *http.Request, id proxy.TrustedIdentity) {
		portalCalled = true
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(id.UserName))
	})

	h := srv.TrustedHeaderHandler()

	// 404/405 routes (including unknown /api/v1/me/* and wrong method on /api/v1/shared/usage) do NOT auto-provision.
	for _, tc := range []struct {
		method string
		path   string
		ident  string
	}{
		{http.MethodGet, "/metrics", "probe1@example.com"},
		{http.MethodGet, "/api/v1/me/does-not-exist", "probe2@example.com"},
		{http.MethodDelete, "/api/v1/shared/usage", "probe3@example.com"},
		{http.MethodGet, "/api/v1/me/status", "probe4@example.com"},
	} {
		req, reqErr := http.NewRequestWithContext(context.Background(), tc.method, "http://example.com"+tc.path, nil)
		require.NoError(t, reqErr)
		req.Header.Set("Tailscale-User-Login", tc.ident)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusUnauthorized, rec.Code, "%s %s", tc.method, tc.path)
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		_, ok := eng.LookupTrustedIdentity(tc.ident)
		require.False(t, ok, "%s %s must not provision", tc.method, tc.path)
	}

	// Portal route provisions with RFC 2047 name decoding.
	reqPortal, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://example.com/", nil)
	require.NoError(t, err)
	reqPortal.Header.Set("Tailscale-User-Login", "bob@example.com")
	reqPortal.Header.Set("Tailscale-User-Name", "=?UTF-8?Q?Bob_J=C3=B6nes?=")
	recPortal := httptest.NewRecorder()
	h.ServeHTTP(recPortal, reqPortal)
	require.Equal(t, http.StatusOK, recPortal.Code)
	require.True(t, portalCalled)
	require.Equal(t, "Bob Jönes", recPortal.Body.String())

	// Multi-value name header is ignored on provisioning.
	reqMulti, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://example.com/usage", nil)
	require.NoError(t, err)
	reqMulti.Header.Set("Tailscale-User-Login", "carol@example.com")
	reqMulti.Header.Add("Tailscale-User-Name", "One")
	reqMulti.Header.Add("Tailscale-User-Name", "Two")
	recMulti := httptest.NewRecorder()
	h.ServeHTTP(recMulti, reqMulti)
	require.Equal(t, http.StatusOK, recMulti.Code)
	require.Equal(t, "carol", recMulti.Body.String())

	// Inference request provisions and strips both trusted_header and trusted_name_header outbound.
	reqInf, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodPost,
		"http://example.com/v1/chat/completions",
		strings.NewReader(`{"model":"m1"}`),
	)
	require.NoError(t, err)
	reqInf.Header.Set("Tailscale-User-Login", "dave@example.com")
	reqInf.Header.Set("Tailscale-User-Name", "Dave")
	recInf := httptest.NewRecorder()
	h.ServeHTTP(recInf, reqInf)
	require.Equal(t, http.StatusOK, recInf.Code)
	seen := <-seenCh
	require.Empty(t, seen.ident)
	require.Empty(t, seen.name)

	// Unwritable state file returns 503 provision_failed with Cache-Control: no-store.
	badPath := filepath.Join(t.TempDir(), "state.yaml")
	rbEng, err := policy.New(cfg, badPath, time.Now)
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(badPath, 0o700))
	rbSrv, err := proxy.New(cfg, rbEng, col, nil, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	reqFail, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodGet,
		"http://example.com/v1/kapi/status",
		nil,
	)
	require.NoError(t, err)
	reqFail.Header.Set("Tailscale-User-Login", "eve@example.com")
	recFail := httptest.NewRecorder()
	rbSrv.TrustedHeaderHandler().ServeHTTP(recFail, reqFail)
	require.Equal(t, http.StatusServiceUnavailable, recFail.Code)
	require.Equal(t, "no-store", recFail.Header().Get("Cache-Control"))
	require.Contains(t, recFail.Body.String(), "provision_failed")
}
