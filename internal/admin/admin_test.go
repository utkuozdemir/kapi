package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/api"
	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func doAPI(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()

	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}

	req := httptest.NewRequestWithContext(t.Context(), method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

func TestAdminSPAAndMetricsEndpoints(t *testing.T) {
	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
	cfg.DefaultUpstreams = []string{"mac"}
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

	reg := prometheus.NewRegistry()
	_ = metrics.New(eng, reg)

	srv, err := admin.New(
		eng,
		reg,
		nil,
		slog.New(slog.DiscardHandler),
	)
	require.NoError(t, err)
	srv.SetUIFS(fstest.MapFS{
		"index.html":            {Data: []byte("<!doctype html><div id=\"app\"></div>")},
		"assets/index-test.js":  {Data: []byte("console.log('ok')")},
		"assets/index-test.css": {Data: []byte("body{}")},
	})
	h := srv.LocalHandler()

	// All SPA routes serve index.html without caching.
	for _, path := range []string{"/", "/users", "/models", "/activity", "/usage", "/settings"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, rec.Code, "path %s", path)
		require.Contains(t, rec.Header().Get("Content-Type"), "text/html")
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		require.Contains(t, rec.Body.String(), `<div id="app"></div>`)
	}

	// Hashed assets are served with immutable cache headers, missing assets 404.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/assets/index-test.js", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "public, max-age=31536000, immutable", rec.Header().Get("Cache-Control"))

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/assets/missing.js", nil))
	require.Equal(t, http.StatusNotFound, rec.Code)

	require.NoError(t, eng.SetAccessLevel("mac", "alice", policy.AccessLevelHigh, 0))

	// Cross-origin changes are rejected by http.NewCrossOriginProtection with the API JSON error shape.
	evilReq := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPut,
		"/api/v1/users/alice/access-level",
		strings.NewReader(`{"level":"normal","pool":"mac"}`),
	)
	evilReq.Header.Set("Origin", "https://evil.example")
	evilReq.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, evilReq)
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.JSONEq(t,
		`{"error":{"code":"forbidden","message":"cross-origin request rejected","type":"invalid_request_error"}}`,
		rec.Body.String())
	require.Len(t, eng.Snapshot().Pools[0].AccessLevels, 1)

	// Legacy routes are gone.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/status"},
		{http.MethodPost, "/reserve"},
		{http.MethodGet, "/unknown-page"},
	} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil))
		require.Equal(t, http.StatusNotFound, rec.Code, "%s %s", tc.method, tc.path)
	}

	// Prometheus metrics endpoint works.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `kapi_pool_access_level{pool="mac"} 1`)
}

func TestAdminUnbuiltUIFallback(t *testing.T) {
	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
	cfg.DefaultUpstreams = []string{"mac"}
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "k1"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)

	srv, err := admin.New(eng, nil, nil, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	srv.SetUIFS(fstest.MapFS{".keep": {Data: nil}})
	h := srv.LocalHandler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), "task web")
}

func TestAdminStatusModelURLsAndMaintenance(t *testing.T) {
	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
	cfg.DefaultUpstreams = []string{"mac"}
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "k1"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/org/model-a", "mac/custom-model", "mac/local-slug"})
	require.NoError(t, eng.SetModelDetails("mac/custom-model", config.ModelConfig{URL: "https://example.com/custom"}))

	srv, err := admin.New(
		eng,
		nil,
		nil,
		slog.New(slog.DiscardHandler),
	)
	require.NoError(t, err)
	srv.SetMeta(admin.Meta{
		ModelURLTemplate: "https://huggingface.co/models?search={{.ID}}",
	})
	h := srv.LocalHandler()

	rec := doAPI(t, h, http.MethodGet, "/api/v1/status", "")
	require.Equal(t, http.StatusOK, rec.Code)

	var st api.Status
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &st))
	urls := map[string]string{}
	for _, m := range st.Models {
		if m.Url != nil {
			urls[m.Id] = *m.Url
		}
	}
	require.Equal(t, "https://huggingface.co/org/model-a", urls["mac/org/model-a"])
	require.Equal(t, "https://example.com/custom", urls["mac/custom-model"])
	require.Equal(t, "https://huggingface.co/models?search=local-slug", urls["mac/local-slug"])

	rec = doAPI(t, h, http.MethodPut, "/api/v1/maintenance", `{"reason":"swapping models"}`)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	require.True(t, eng.Snapshot().Maintenance)

	rec = doAPI(t, h, http.MethodDelete, "/api/v1/maintenance", "")
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	require.False(t, eng.Snapshot().Maintenance)
}

func TestAdminStaticAssets(t *testing.T) {
	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
	cfg.DefaultUpstreams = []string{"mac"}
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "k1"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)

	srv, err := admin.New(eng, nil, nil, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	h := srv.LocalHandler()

	for _, path := range []string{
		"/static/logo.png",
		"/static/logo-small.svg",
		"/static/favicon.svg",
		"/static/favicon-32.png",
		"/static/apple-touch-icon.png",
		"/static/icon-192.png",
		"/static/icon-512.png",
		"/apple-touch-icon.png",
		"/favicon.ico",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, rec.Code, "path %s", path)
		require.NotEmpty(t, rec.Body.Bytes(), "path %s", path)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/manifest.webmanifest", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "application/manifest+json", rec.Header().Get("Content-Type"))
	require.Equal(t, "no-cache", rec.Header().Get("Cache-Control"))

	var manifest struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		StartURL string `json:"start_url"`
		Scope    string `json:"scope"`
		Display  string `json:"display"`
		Icons    []struct {
			Src   string `json:"src"`
			Sizes string `json:"sizes"`
			Type  string `json:"type"`
		} `json:"icons"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &manifest))
	require.Equal(t, "./", manifest.ID)
	require.Equal(t, "kapi", manifest.Name)
	require.Equal(t, "./", manifest.StartURL)
	require.Equal(t, "./", manifest.Scope)
	require.Equal(t, "standalone", manifest.Display)
	require.Len(t, manifest.Icons, 2)

	for i, size := range []int{192, 512} {
		require.Equal(t, "static/icon-"+strconv.Itoa(size)+".png", manifest.Icons[i].Src)
		require.Equal(t, strconv.Itoa(size)+"x"+strconv.Itoa(size), manifest.Icons[i].Sizes)
		require.Equal(t, "image/png", manifest.Icons[i].Type)

		iconRec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/"+manifest.Icons[i].Src, nil)
		h.ServeHTTP(iconRec, req)
		require.Equal(t, http.StatusOK, iconRec.Code)
		iconConfig, err := png.DecodeConfig(bytes.NewReader(iconRec.Body.Bytes()))
		require.NoError(t, err)
		require.Equal(t, size, iconConfig.Width)
		require.Equal(t, size, iconConfig.Height)
	}
}

func FuzzAdminEndpoints(f *testing.F) {
	f.Add(http.MethodGet, "/", "")
	f.Add(http.MethodGet, "/users", "")
	f.Add(http.MethodGet, "/models", "")
	f.Add(http.MethodGet, "/activity", "")
	f.Add(http.MethodGet, "/settings", "")
	f.Add(http.MethodGet, "/assets/missing.js", "")
	f.Add(http.MethodGet, "/manifest.webmanifest", "")
	f.Add(http.MethodGet, "/static/icon-192.png", "")
	f.Add(http.MethodGet, "/static/icon-512.png", "")
	f.Add(http.MethodGet, "/api/v1/status", "")
	f.Add(http.MethodGet, "/api/v1/config", "")
	f.Add(http.MethodGet, "/api/v1/activity?result=denied&limit=5", "")
	f.Add(http.MethodGet, "/api/v1/users/alice/portal/me/status", "")
	f.Add(http.MethodGet, "/api/v1/users/alice/portal/me/activity?limit=5", "")
	f.Add(http.MethodPost, "/api/v1/users/alice/portal/me/keys", `{"name":"laptop"}`)
	f.Add(http.MethodPut, "/api/v1/users/alice/access-level", `{"level":"low","pool":"mac"}`)
	f.Add(http.MethodPut, "/api/v1/users/alice/pause", `{"duration":"30m","reason":"busy"}`)
	f.Add(http.MethodPut, "/api/v1/users/alice/access-level", `{"pool":"mac","level":"high","duration":"20m"}`)
	f.Add(http.MethodPatch, "/api/v1/models", `{"model":"mac/m1","member_enabled":true}`)
	f.Add(http.MethodPatch, "/api/v1/models/access", `{"rules":[{"user":"alice","model":"mac/m1","access":"allow"}]}`)

	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
	cfg.DefaultUpstreams = []string{"mac"}
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "k1"}}

	eng, err := policy.New(cfg, "", time.Now)
	if err != nil {
		f.Fatal(err)
	}
	eng.UpdateDiscoveredModels([]string{"mac/m1"})

	srv, err := admin.New(
		eng,
		nil,
		nil,
		slog.New(slog.DiscardHandler),
	)
	if err != nil {
		f.Fatal(err)
	}
	h := srv.LocalHandler()

	f.Fuzz(func(_ *testing.T, method, path, body string) {
		if method == "" {
			method = http.MethodGet
		}

		req, err := http.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
		if err != nil {
			return
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
	})
}
