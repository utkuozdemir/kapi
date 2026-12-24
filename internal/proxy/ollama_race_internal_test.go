package proxy

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func TestOllamaMetadataDoesNotChangePublishedModels(t *testing.T) {
	const n = 8
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			data := make([]string, 0, n)
			for i := range n {
				data = append(data, fmt.Sprintf(`{"id":"m%d:latest"}`, i))
			}
			_, _ = fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(data, ","))
		case "/api/ps":
			_, _ = w.Write([]byte(`{"models":[{"name":"m0:latest","size_vram":5}]}`))
		case "/api/show":
			_, _ = w.Write([]byte(`{"capabilities":["completion","tools"]}`))
		}
	}))
	defer up.Close()
	cfg := config.Default()
	SetUpstream(&cfg, config.UpstreamConfig{URL: up.URL, Type: "ollama"})
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"a": {User: "alice", Key: "k"}}
	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	s, err := New(cfg, eng, nil, nil, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.NoError(t, s.RefreshModels(t.Context()))

	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for ctx.Err() == nil {
				_ = eng.ModelRuntimeState("mac/m1:latest")
			}
		})
	}
	for range 300 {
		clear(s.upstreams[0].ollamaMeta) // the same as an expired cache
		s.pollRuntimeOnce(ctx, s.upstreams[0], "")
	}
	cancel()
	wg.Wait()
}
