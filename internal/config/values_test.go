package config_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

const minimalUsers = `
users:
  alice: {name: Alice, role: admin}
clients:
  alice_cli: {user: alice, key: k}
`

func TestDurationNeedsUnit(t *testing.T) {
	for _, y := range []string{
		"upstreams: {mac: {url: 'http://x'}}\npools: {mac: {queue_timeout: 240}}",
		"upstreams: {mac: {url: 'http://x', header_timeout: 1.5}}",
		"upstreams: {mac: {url: 'http://x'}}\nstorage: {retention: 30}",
		"upstreams: {mac: {url: 'http://x'}}\npolicy: {budgets: {d: {window: 24h, max_active_time: 3600}}}",
	} {
		_, err := config.LoadBytes([]byte(y + minimalUsers))
		require.ErrorContains(t, err, "has no unit", y)
	}

	cfg, err := config.LoadBytes(
		[]byte("upstreams: {mac: {url: 'http://x'}}\npools: {mac: {queue_timeout: 0}}" + minimalUsers),
	)
	require.NoError(t, err)
	require.Zero(t, cfg.ResolvedPools()[0].QueueTimeout)
}

func TestEmptyKeysKeepDefaults(t *testing.T) {
	cfg, err := config.LoadBytes([]byte(`
upstreams:
  mac:
    url: http://x
    retry_on_status:
    inject_stream_usage:
pools:
  mac:
    queue_timeout:
storage:
  # retention: 30d
policy:
models:
  mac/m1:
` + minimalUsers))
	require.NoError(t, err)
	require.Equal(t, 4*time.Minute, cfg.ResolvedPools()[0].QueueTimeout)
	require.Equal(t, []int{507}, cfg.ResolvedUpstreams()[0].Config.RetryOnStatus)
	require.True(t, *cfg.ResolvedUpstreams()[0].Config.InjectStreamUsage)
	require.Equal(t, 30*24*time.Hour, cfg.Storage.Retention)
	require.Contains(t, cfg.Models, "mac/m1")
}
