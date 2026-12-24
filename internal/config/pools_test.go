package config_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

func TestPoolsValidationAndResolution(t *testing.T) {
	const people = `
users:
  alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: alice
    key: secret-alice
`

	t.Run("pools with several upstreams", func(t *testing.T) {
		cfg, err := config.LoadBytes([]byte(`
pools:
  mac:
    max_concurrent_requests: 2
    memory: 104GB
  desktop:
    name: The desktop
    max_concurrent_requests: 4
    turn_duration: 45s
upstreams:
  mac:
    url: http://127.0.0.1:8001
  mac_images:
    url: http://127.0.0.1:8002
    pool: MAC
  ollama:
    url: http://127.0.0.1:11434
    pool: desktop
  remote:
    name: Remote API
    url: https://ai.example.com
` + people))
		require.NoError(t, err)
		require.Equal(t, []config.NamedPool{
			{
				ID: "desktop", Name: "The desktop", MaxConcurrentRequests: 4,
				QueueTimeout: 4 * time.Minute, TurnDuration: 45 * time.Second, Upstreams: []string{"ollama"},
			},
			{
				ID: "mac", Name: "mac", MaxConcurrentRequests: 2, Memory: 104_000_000_000,
				QueueTimeout: 4 * time.Minute, TurnDuration: 30 * time.Second, Upstreams: []string{"mac", "mac_images"},
			},
			{
				ID: "remote", Name: "Remote API",
				QueueTimeout: 4 * time.Minute, TurnDuration: 30 * time.Second, Upstreams: []string{"remote"},
			},
		}, cfg.ResolvedPools())
	})

	t.Run("a pool which is neither declared nor an upstream", func(t *testing.T) {
		_, err := config.LoadBytes(
			[]byte("upstreams:\n  a:\n    url: http://127.0.0.1:8001\n    pool: missing\n" + people),
		)
		require.ErrorContains(t, err, "missing")
	})

	t.Run("a pool without upstreams", func(t *testing.T) {
		_, err := config.LoadBytes(
			[]byte("pools:\n  unused:\n    name: Unused\nupstreams:\n  a:\n    url: http://127.0.0.1:8001\n" + people),
		)
		require.ErrorContains(t, err, "unused")
	})
}
