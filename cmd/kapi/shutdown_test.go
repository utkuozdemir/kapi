package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
)

// A stream which outlives the shutdown timeout must still be in the store after shutdown.
func TestShutdownRecordsLongStream(t *testing.T) {
	setShutdownTimeout(t, 50*time.Millisecond)
	lost := 0
	for range 10 {
		started := make(chan struct{})
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"))
			w.(http.Flusher).Flush()
			close(started)
			<-r.Context().Done()
		}))
		cfg := config.Default()
		cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: up.URL}}
		cfg.DefaultUpstreams = []string{"mac"}
		cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
		cfg.Users = map[string]config.UserConfig{"bob": {Name: "Bob", Role: config.RoleMember}}
		cfg.Clients = map[string]config.ClientConfig{"bob_cli": {User: "bob", Key: "sk-bob"}}
		eng, err := policy.New(cfg, "", time.Now)
		require.NoError(t, err)
		eng.UpdateDiscoveredModels([]string{"mac/m1"})
		path := t.TempDir() + "/a.db"
		store, err := activity.Open(activity.Options{Path: path, Logger: slog.New(slog.DiscardHandler)})
		require.NoError(t, err)
		srv, err := proxy.New(cfg, eng, nil, store, slog.New(slog.DiscardHandler))
		require.NoError(t, err)
		l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		addr := l.Addr().String()
		l.Close()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- serveAndShutdown(ctx, slog.New(slog.DiscardHandler), []namedServer{{name: "proxy", srv: &http.Server{Addr: addr, Handler: srv.Handler(), ReadHeaderTimeout: time.Second}}})
		}()
		go func() {
			for range 100 {
				req, _ := http.NewRequestWithContext(
					t.Context(),
					http.MethodPost,
					"http://"+addr+"/v1/chat/completions",
					strings.NewReader(`{"model":"m1","stream":true}`),
				)
				req.Header.Set("Authorization", "Bearer sk-bob")
				resp, err := http.DefaultClient.Do(req)
				if err == nil {
					buf := make([]byte, 1024)
					for err == nil {
						_, err = resp.Body.Read(buf)
					}
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		<-started
		cancel()
		require.NoError(t, <-done)
		require.NoError(t, store.Close()) // same order as run()
		up.Close()
		re, err := activity.Open(activity.Options{Path: path})
		require.NoError(t, err)
		if re.Count() == 0 {
			lost++
		}
		re.Close()
	}
	require.Zero(t, lost, "of 10 interrupted streams were never stored")
}

func setShutdownTimeout(t *testing.T, timeout time.Duration) {
	t.Helper()
	prev := shutdownTimeout
	shutdownTimeout = timeout
	t.Cleanup(func() { shutdownTimeout = prev })
}
