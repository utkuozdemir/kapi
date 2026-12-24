package config_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

func TestMaxUserAPIKeysAndMCPModeValidation(t *testing.T) {
	base := `
upstreams:
  mac:
    url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: alice
    key: secret-key
`

	cfg, err := config.LoadBytes([]byte(base))
	require.NoError(t, err)
	require.Equal(t, 0, cfg.Policy.MaxUserAPIKeys)
	require.Equal(t, config.MCPModeDisabled, cfg.MCP.Mode)

	cfg, err = config.LoadBytes([]byte(base + "\npolicy:\n  max_user_api_keys: 5\nmcp:\n  mode: READ_ONLY\n"))
	require.NoError(t, err)
	require.Equal(t, 5, cfg.Policy.MaxUserAPIKeys)
	require.Equal(t, config.MCPModeReadOnly, cfg.MCP.Mode)

	cfg, err = config.LoadBytes([]byte(base + "\nmcp:\n  mode: read_write\n"))
	require.NoError(t, err)
	require.Equal(t, config.MCPModeReadWrite, cfg.MCP.Mode)

	_, err = config.LoadBytes([]byte(base + "\npolicy:\n  max_user_api_keys: -1\n"))
	require.Error(t, err)

	_, err = config.LoadBytes([]byte(base + "\nmcp:\n  mode: bogus\n"))
	require.Error(t, err)
}

func TestLoadIgnoresKAPIAdminURLEnv(t *testing.T) {
	t.Setenv("KAPI_ADMIN_URL", "http://127.0.0.1:19090")
	t.Setenv("KAPI_UPSTREAMS__MAC__URL", "http://127.0.0.1:8000")
	t.Setenv("KAPI_USERS__ALICE__NAME", "Alice")
	t.Setenv("KAPI_USERS__ALICE__ROLE", "admin")
	t.Setenv("KAPI_CLIENTS__ALICE_CLI__USER", "alice")
	t.Setenv("KAPI_CLIENTS__ALICE_CLI__KEY", "secret-key")

	cfg, err := config.Load(nil, nil)
	require.NoError(t, err)
	require.Equal(t, "http://127.0.0.1:8000", cfg.Upstreams["mac"].URL)
}
