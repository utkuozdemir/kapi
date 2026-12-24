package admin_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
)

func TestPortalAPIKeyEndpointsAndIsolation(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	// Disabled by default (max_user_api_keys == 0) returns 403.
	disabledFix := newPortalFixture(t)
	rec := doReq(
		disabledFix.trustedH,
		http.MethodPost,
		"/api/v1/me/keys",
		portalBobIdentity,
		`{"name":"laptop"}`,
		nil,
	)
	require.Equal(t, http.StatusForbidden, rec.Code)

	// Enabled with max_user_api_keys: 1.
	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
	cfg.DefaultUpstreams = []string{"mac"}
	cfg.TrustedHeader = portalTrustedHeaderName
	cfg.Policy.MaxUserAPIKeys = 1
	cfg.UI.ProxyURL = "https://proxy.example/v1"
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleMember, Identity: "alice@example.com"},
		"bob":   {Name: "Bob", Role: config.RoleMember, Identity: "bob@example.com"},
	}

	eng, err := policy.New(cfg, t.TempDir()+"/state.yaml", func() time.Time { return now })
	require.NoError(t, err)
	proxySrv, err := proxy.New(cfg, eng, nil, nil, nil)
	require.NoError(t, err)
	adminSrv, err := admin.New(eng, nil, nil, nil)
	require.NoError(t, err)
	adminSrv.SetMeta(admin.Meta{Version: "test", ProxyURL: cfg.UI.ProxyURL, Config: &cfg})
	proxySrv.SetPortalHandler(func(w http.ResponseWriter, r *http.Request, id proxy.TrustedIdentity) {
		adminSrv.ServePortal(w, r, admin.PortalCaller{
			UserID:   id.UserID,
			UserName: id.UserName,
			ClientID: id.ClientID,
			Role:     id.Role,
		})
	})

	portalH := proxySrv.TrustedHeaderHandler()
	adminH := adminSrv.LocalHandler()

	// Create key as Alice -> 201 with secret returned once.
	rec = doReq(portalH, http.MethodPost, "/api/v1/me/keys", "alice@example.com", `{"name":"laptop"}`, nil)
	require.Equal(t, http.StatusCreated, rec.Code)
	var created struct {
		Client struct {
			ID string `json:"id"`
		} `json:"client"`
		Secret string `json:"secret"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	require.NotEmpty(t, created.Client.ID)
	require.NotEmpty(t, created.Secret)

	// Cap reached -> 409.
	rec = doReq(portalH, http.MethodPost, "/api/v1/me/keys", "alice@example.com", `{"name":"second"}`, nil)
	require.Equal(t, http.StatusConflict, rec.Code)

	// Status never leaks secret or key_sha256, and includes proxy_url + max_api_keys.
	rec = doReq(portalH, http.MethodGet, "/api/v1/me/status", "alice@example.com", "", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	statusBody := rec.Body.String()
	require.NotContains(t, statusBody, created.Secret)
	require.NotContains(t, statusBody, "key_sha256")
	require.Contains(t, statusBody, "https://proxy.example/v1")

	// Bob gets 404 trying to revoke Alice's key.
	rec = doReq(portalH, http.MethodDelete, "/api/v1/me/keys/"+created.Client.ID, "bob@example.com", "", nil)
	require.Equal(t, http.StatusNotFound, rec.Code)

	// Admin can revoke Alice's key via DELETE /api/v1/clients/{id}.
	rec = doReq(adminH, http.MethodDelete, "/api/v1/clients/"+created.Client.ID, "", "", nil)
	require.Equal(t, http.StatusNoContent, rec.Code)

	// Revoking again returns 404.
	rec = doReq(adminH, http.MethodDelete, "/api/v1/clients/"+created.Client.ID, "", "", nil)
	require.Equal(t, http.StatusNotFound, rec.Code)
}
