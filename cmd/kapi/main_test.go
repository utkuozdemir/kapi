package main

import (
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
)

func TestBuildHTTPServersTimeouts(t *testing.T) {
	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
	cfg.DefaultUpstreams = []string{"mac"}
	cfg.TrustedProxyListen = "127.0.0.1:8081"
	cfg.TrustedHeader = "Tailscale-User-Login"
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin, Identity: "alice@example.com"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)

	logger := slog.New(slog.DiscardHandler)
	proxySrv, err := proxy.New(cfg, eng, nil, nil, logger)
	require.NoError(t, err)

	adminSrv, err := admin.New(eng, nil, nil, logger)
	require.NoError(t, err)

	servers := buildHTTPServers(cfg, "test", proxySrv, adminSrv)
	require.Len(t, servers, 3)

	byName := map[string]namedServer{}
	for _, ns := range servers {
		byName[ns.name] = ns
	}

	for _, name := range []string{"proxy", "trusted-header proxy"} {
		srv := byName[name].srv
		require.Equal(t, readHeaderTimeout, srv.ReadHeaderTimeout, name)
		require.Equal(t, idleTimeout, srv.IdleTimeout, name)
		require.Zero(t, srv.ReadTimeout, name)
		require.Zero(t, srv.WriteTimeout, name)
	}

	adminHTTP := byName["admin"].srv
	require.Equal(t, readHeaderTimeout, adminHTTP.ReadHeaderTimeout)
	require.Equal(t, adminReadTimeout, adminHTTP.ReadTimeout)
	require.Equal(t, adminWriteTimeout, adminHTTP.WriteTimeout)
	require.Equal(t, idleTimeout, adminHTTP.IdleTimeout)
}

func TestOldUpstreamID(t *testing.T) {
	mac := map[string]config.UpstreamConfig{"mac": {}}
	two := map[string]config.UpstreamConfig{"mac": {}, "pc": {}}
	for name, tt := range map[string]struct {
		cfg  config.Config
		want string
	}{
		"one upstream":         {config.Config{Upstreams: mac}, "mac"},
		"first default":        {config.Config{Upstreams: two, DefaultUpstreams: []string{"pc", "mac"}}, "pc"},
		"unclear":              {config.Config{Upstreams: two}, ""},
		"default still in use": {config.Config{Upstreams: map[string]config.UpstreamConfig{"default": {}}}, ""},
	} {
		require.Equal(t, tt.want, oldUpstreamID(tt.cfg), name)
	}
}
