package config_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

func TestConfigQueueValidation(t *testing.T) {
	newConfig := func(pool config.PoolConfig) config.Config {
		cfg := config.Default()
		cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
		cfg.Pools = map[string]config.PoolConfig{"mac": pool}
		cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
		cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "k-alice"}}

		return cfg
	}

	t.Run("defaults", func(t *testing.T) {
		cfg := newConfig(config.PoolConfig{})
		require.NoError(t, cfg.Validate())
		require.Equal(t, 4*time.Minute, cfg.ResolvedPools()[0].QueueTimeout)
		require.Equal(t, 30*time.Second, cfg.ResolvedPools()[0].TurnDuration)
	})

	t.Run("a timeout of zero turns the queue off", func(t *testing.T) {
		cfg := newConfig(config.PoolConfig{QueueTimeout: new(time.Duration(0))})
		require.NoError(t, cfg.Validate())
		require.Zero(t, cfg.ResolvedPools()[0].QueueTimeout)
	})

	t.Run("invalid values", func(t *testing.T) {
		require.ErrorContains(
			t,
			newConfig(config.PoolConfig{TurnDuration: new(time.Duration(0))}).Validate(),
			"turn_duration",
		)
		require.ErrorContains(
			t,
			newConfig(config.PoolConfig{QueueTimeout: new(-time.Second)}).Validate(),
			"queue_timeout",
		)
	})
}
