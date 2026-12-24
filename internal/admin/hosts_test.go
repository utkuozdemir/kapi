package admin_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func TestAdminHostNames(t *testing.T) {
	t.Parallel()

	cfg := config.Default()
	cfg.AdminHosts = []string{"kapi.example.com"}
	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	srv, err := admin.New(eng, prometheus.NewRegistry(), nil, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	srv.SetMeta(admin.Meta{Config: &cfg})
	h := srv.Handler()

	for host, want := range map[string]int{
		"localhost:9090":              http.StatusOK,
		"127.0.0.1:9090":              http.StatusOK,
		"10.1.2.3":                    http.StatusOK,
		"[::1]:9090":                  http.StatusOK,
		"[fd00::1]":                   http.StatusOK,
		"nas:9090":                    http.StatusOK,
		"nas.local:9090":              http.StatusOK,
		"kapi.ai.svc:9090":            http.StatusOK,
		"kapi.ai.svc.cluster.local":   http.StatusOK,
		"KAPI.example.com.:443":       http.StatusOK,
		"evil.example":                http.StatusForbidden,
		"evil.example:9090":           http.StatusForbidden,
		"evil.kapi.example.com":       http.StatusForbidden,
		"kapi.example.com.evil.test":  http.StatusForbidden,
		"127.0.0.1.evil.example:9090": http.StatusForbidden,
		"localhost.evil.example":      http.StatusForbidden,
	} {
		for _, path := range []string{"/healthz", "/metrics", "/api/v1/status"} {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
			req.Host = host
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			require.Equal(t, want, rec.Code, "%s%s", host, path)
		}
	}

	// A website which points its own domain at kapi sends a matching origin.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/maintenance", nil)
	req.Host = "evil.example"
	req.Header.Set("Origin", "http://evil.example")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Contains(t, rec.Body.String(), "admin_hosts")
}
