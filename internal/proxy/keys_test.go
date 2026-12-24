package proxy_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/fakebackend"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
)

func TestPortalAPIKeyAuthMetricsAndRevocation(t *testing.T) {
	backend := fakebackend.New(fakebackend.Config{
		Type: "generic",
		Models: []fakebackend.Model{
			{ID: "m1"},
		},
	})
	defer backend.Close()

	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: backend.URL})
	cfg.TrustedHeader = "X-User"
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Policy.MaxUserAPIKeys = 2
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleMember, Identity: "alice@example.com"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	reg := prometheus.NewRegistry()
	col := metrics.New(eng, reg)
	store, err := activity.Open(activity.Options{Path: ":memory:", Capacity: 50})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	srv, err := proxy.New(cfg, eng, col, store, nil)
	require.NoError(t, err)
	require.NoError(t, srv.RefreshModels(t.Context()))

	keyClient, secret, err := eng.CreateUserAPIKey("alice", "cli")
	require.NoError(t, err)

	// Valid on --proxy-listen.
	proxyTS := httptest.NewServer(srv.Handler())
	defer proxyTS.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, proxyTS.URL+"/v1/models", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	// Rejected on --trusted-proxy-listen (API keys are ignored there).
	trustedTS := httptest.NewServer(srv.TrustedHeaderHandler())
	defer trustedTS.Close()

	req, err = http.NewRequestWithContext(context.Background(), http.MethodGet, trustedTS.URL+"/v1/models", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	// Inference POST emits client="_portal" in Prometheus while activity keeps real keyClient.ID.
	chatReq, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodPost,
		proxyTS.URL+"/v1/chat/completions",
		bytes.NewReader([]byte(`{"model":"m1","messages":[{"role":"user","content":"hi"}]}`)),
	)
	require.NoError(t, err)
	chatReq.Header.Set("Authorization", "Bearer "+secret)
	chatReq.Header.Set("Content-Type", "application/json")
	chatResp, err := http.DefaultClient.Do(chatReq)
	require.NoError(t, err)
	_ = chatResp.Body.Close()
	require.Equal(t, http.StatusOK, chatResp.StatusCode)

	mfs, err := reg.Gather()
	require.NoError(t, err)
	sawPortalLabel := false
	sawRealIDLabel := false
	for _, mf := range mfs {
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "client" {
					if lp.GetValue() == policy.PortalMetricsClientLabel {
						sawPortalLabel = true
					}
					if lp.GetValue() == keyClient.ID {
						sawRealIDLabel = true
					}
				}
			}
		}
	}
	require.True(t, sawPortalLabel)
	require.False(t, sawRealIDLabel)

	page := store.Query(activity.Query{Limit: 10})
	require.Len(t, page.Events, 1)
	require.Equal(t, keyClient.ID, page.Events[0].ClientID)

	// Revoke immediately invalidates the key on --proxy-listen.
	require.NoError(t, eng.RevokeAPIKey(keyClient.ID, "alice"))
	req, err = http.NewRequestWithContext(context.Background(), http.MethodGet, proxyTS.URL+"/v1/models", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}
