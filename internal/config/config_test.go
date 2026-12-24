package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

func TestLoadLayeredConfigAndEnv(t *testing.T) {
	dir := t.TempDir()
	basePath := filepath.Join(dir, "config.yaml")
	secretPath := filepath.Join(dir, "secrets.yaml")

	baseYAML := `
upstream:
  url: http://127.0.0.1:8000
policy:
  default_member_access: deny
  activity_buffer_size: 77
users:
  alice:
    name: Alice
    role: admin
  bob:
    name: Bob
    role: member
clients:
  alice_cli:
    user: alice
  bob_default:
    user: bob
`
	overlayYAML := `
clients:
  bob_default:
    key: sk-bob-test
`

	require.NoError(t, os.WriteFile(basePath, []byte(baseYAML), 0o600))
	require.NoError(t, os.WriteFile(secretPath, []byte(overlayYAML), 0o600))

	t.Setenv("KAPI_CLIENTS__ALICE_CLI__KEY", "sk-alice-env")
	t.Setenv("KAPI_UPSTREAM__RETRY_ON_STATUS", "507,503")
	t.Setenv("KAPI_SERVICE_HOST", "10.96.0.1")
	t.Setenv("KAPI_PORT_8080_TCP_ADDR", "10.96.0.1")
	t.Setenv("KAPI_ADMIN_SERVICE_PORT", "9090")

	flags := pflag.NewFlagSet("test", pflag.ContinueOnError)
	flags.StringArray("config", nil, "")
	flags.String("proxy-listen", ":8080", "")
	flags.String("admin-listen", ":9090", "")
	flags.String("state-file", "state.yaml", "")
	flags.Bool("demo", false, "")
	require.NoError(t, flags.Parse([]string{"--config", basePath, "--admin-listen", ":9999"}))

	cfg, err := config.Load([]string{basePath, secretPath}, flags)
	require.NoError(t, err)

	require.Equal(t, ":8080", cfg.ProxyListen)
	require.Equal(t, ":9999", cfg.AdminListen)
	require.Equal(t, 77, cfg.Policy.ActivityBufferSize)
	require.Equal(t, []int{507, 503}, cfg.Upstream.RetryOnStatus)
	require.Empty(t, cfg.Upstream.APIKey)

	require.Equal(t, "sk-alice-env", cfg.Clients["alice_cli"].Key)
	require.Equal(t, "alice", cfg.Clients["alice_cli"].User)
	require.Equal(t, "sk-bob-test", cfg.Clients["bob_default"].Key)
	require.Equal(t, []string{"alice", "bob"}, cfg.SortedUserIDs())
}

func TestValidateRejectsInvalidConfigs(t *testing.T) {
	tests := []struct {
		name string
		yaml string
	}{
		{
			name: "uppercase user id",
			yaml: `
upstream:
  url: http://127.0.0.1:8000
users:
  Alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: Alice
    key: k1
`,
		},
		{
			name: "duplicate client keys",
			yaml: `
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  c1:
    user: alice
    key: same
  c2:
    user: alice
    key: same
`,
		},
		{
			name: "unknown yaml field",
			yaml: `
upstream:
  url: http://127.0.0.1:8000
  typo_field: true
users:
  alice:
    name: Alice
    role: admin
clients:
  c1:
    user: alice
    key: k1
`,
		},
		{
			name: "same proxy and admin listen",
			yaml: `
proxy_listen: ":8080"
admin_listen: ":8080"
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  c1:
    user: alice
    key: k1
`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := config.LoadBytes([]byte(tc.yaml))
			require.Error(t, err)
		})
	}
}

func TestLoadTrustedHeaderConfig(t *testing.T) {
	t.Run("valid yaml with key, identity, and dual clients", func(t *testing.T) {
		raw := `
trusted_proxy_listen: "127.0.0.1:8081"
trusted_header: "Tailscale-User-Login"
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
  bob:
    name: Bob
    role: member
clients:
  alice_cli:
    user: alice
    key: sk-alice
    identity: alice@example.com
  bob_ts:
    user: bob
    identity: bob@example.com
  bob_key:
    user: bob
    key: sk-bob
`
		cfg, err := config.LoadBytes([]byte(raw))
		require.NoError(t, err)
		require.Equal(t, "127.0.0.1:8081", cfg.TrustedProxyListen)
		require.Equal(t, "Tailscale-User-Login", cfg.TrustedHeader)
		require.Equal(t, "bob@example.com", cfg.Clients["bob_ts"].Identity)
	})

	t.Run("whitespace-only trusted listen is normalized to empty", func(t *testing.T) {
		raw := `
trusted_proxy_listen: "   "
trusted_header: "   "
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: alice
    key: sk-alice
`
		cfg, err := config.LoadBytes([]byte(raw))
		require.NoError(t, err)
		require.Empty(t, cfg.TrustedProxyListen)
		require.Empty(t, cfg.TrustedHeader)
	})

	t.Run("upstream metadata and model links", func(t *testing.T) {
		raw := `
upstream:
  name: mac-studio
  type: OMLX
  url: http://127.0.0.1:8000
ui:
  model_url_template: "https://huggingface.co/models?search={{.ID}}"
models:
  local-model:
    url: https://example.com/models/local
users:
  alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: alice
    key: sk-alice
`
		cfg, err := config.LoadBytes([]byte(raw))
		require.NoError(t, err)
		require.Equal(t, "mac-studio", cfg.Upstream.Name)
		require.Equal(t, "omlx", cfg.Upstream.Type)
		require.Equal(t, "https://example.com/models/local", cfg.Models["local-model"].URL)

		badType := strings.ReplaceAll(raw, "type: OMLX", "type: unknown-engine")
		_, err = config.LoadBytes([]byte(badType))
		require.Error(t, err)

		badModelURL := strings.ReplaceAll(raw, "https://example.com/models/local", "ftp://bad.example/m")
		_, err = config.LoadBytes([]byte(badModelURL))
		require.Error(t, err)
	})

	t.Run("cli flags and env vars", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.yaml")
		require.NoError(t, os.WriteFile(cfgPath, []byte(`
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: alice
`), 0o600))

		t.Setenv("KAPI_CLIENTS__ALICE_CLI__IDENTITY", "alice@example.com")

		flags := pflag.NewFlagSet("kapi", pflag.ContinueOnError)
		flags.String("trusted-proxy-listen", "", "")
		flags.String("trusted-header", "", "")
		require.NoError(t, flags.Parse([]string{
			"--trusted-proxy-listen=127.0.0.1:8081",
			"--trusted-header=Tailscale-User-Login",
		}))

		cfg, err := config.Load([]string{cfgPath}, flags)
		require.NoError(t, err)
		require.Equal(t, "127.0.0.1:8081", cfg.TrustedProxyListen)
		require.Equal(t, "Tailscale-User-Login", cfg.TrustedHeader)
		require.Equal(t, "alice@example.com", cfg.Clients["alice_cli"].Identity)
	})

	invalidCases := []struct {
		name string
		yaml string
	}{
		{
			name: "listen without header",
			yaml: `
trusted_proxy_listen: "127.0.0.1:8081"
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  c1:
    user: alice
    key: k1
`,
		},
		{
			name: "header without listen",
			yaml: `
trusted_header: "Tailscale-User-Login"
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  c1:
    user: alice
    key: k1
`,
		},
		{
			name: "trusted listen matches proxy listen",
			yaml: `
proxy_listen: ":8080"
trusted_proxy_listen: ":8080"
trusted_header: "Tailscale-User-Login"
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  c1:
    user: alice
    key: k1
`,
		},
		{
			name: "trusted listen matches admin listen",
			yaml: `
admin_listen: ":9090"
trusted_proxy_listen: ":9090"
trusted_header: "Tailscale-User-Login"
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  c1:
    user: alice
    key: k1
`,
		},
		{
			name: "invalid header name with space",
			yaml: `
trusted_proxy_listen: ":8081"
trusted_header: "Bad Header"
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  c1:
    user: alice
    key: k1
`,
		},
		{
			name: "disallowed header Authorization",
			yaml: `
trusted_proxy_listen: ":8081"
trusted_header: "Authorization"
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  c1:
    user: alice
    key: k1
`,
		},
		{
			name: "disallowed header Cookie",
			yaml: `
trusted_proxy_listen: ":8081"
trusted_header: "Cookie"
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  c1:
    user: alice
    key: k1
`,
		},
		{
			name: "identity-only client without trusted listener",
			yaml: `
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  c1:
    user: alice
    identity: alice@example.com
`,
		},
		{
			name: "client with neither key nor identity",
			yaml: `
trusted_proxy_listen: ":8081"
trusted_header: "Tailscale-User-Login"
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  c1:
    user: alice
`,
		},
		{
			name: "duplicate identity case-insensitive",
			yaml: `
trusted_proxy_listen: ":8081"
trusted_header: "Tailscale-User-Login"
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  c1:
    user: alice
    identity: Alice@Example.com
  c2:
    user: alice
    identity: alice@example.com
`,
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := config.LoadBytes([]byte(tc.yaml))
			require.Error(t, err)
		})
	}
}

func TestActivityBufferSizeValidation(t *testing.T) {
	base := "upstream:\n  url: http://127.0.0.1:8000\nusers:\n  a:\n    name: A\n    role: admin\nclients:\n  c:\n    user: a\n    key: k\n"
	defaultCfg, err := config.LoadBytes([]byte(base))
	require.NoError(t, err)
	require.Equal(t, 1000, defaultCfg.Policy.ActivityBufferSize)

	cfg, err := config.LoadBytes([]byte(base + "policy:\n  activity_buffer_size: 500\n"))
	require.NoError(t, err)
	require.Equal(t, 500, cfg.Policy.ActivityBufferSize)

	_, err = config.LoadBytes([]byte(base + "policy:\n  activity_buffer_size: -1\n"))
	require.Error(t, err)

	_, err = config.LoadBytes([]byte(base + "policy:\n  activity_buffer_size: 10001\n"))
	require.Error(t, err)
}

func TestModelScoresAndTagsValidation(t *testing.T) {
	base := "upstream:\n  url: http://127.0.0.1:8000\nusers:\n  a:\n    name: A\n    role: admin\nclients:\n  c:\n    user: a\n    key: k\n"
	valid := base + `models:
  m1:
    url: https://huggingface.co/org/m1
    tags: ["coding", "128k"]
    scores:
      overall: 84
      coding: 88
      general: 80
      source: Artificial Analysis
      url: https://artificialanalysis.ai/models/m1
`
	cfg, err := config.LoadBytes([]byte(valid))
	require.NoError(t, err)
	require.Equal(t, []string{"coding", "128k"}, cfg.Models["m1"].Tags)
	require.NotNil(t, cfg.Models["m1"].Scores.Overall)
	require.Equal(t, 84, *cfg.Models["m1"].Scores.Overall)
	require.Equal(t, "https://artificialanalysis.ai/models/m1", cfg.Models["m1"].Scores.URL)

	// Non-HTTP score URL rejected.
	_, err = config.LoadBytes([]byte(base + "models:\n  m1:\n    scores:\n      url: javascript:alert(1)\n"))
	require.Error(t, err)
	_, err = config.LoadBytes([]byte(base + "models:\n  m1:\n    scores:\n      url: ftp://example.com/m1\n"))
	require.Error(t, err)

	// Out-of-range score rejected.
	_, err = config.LoadBytes([]byte(base + "models:\n  m1:\n    scores:\n      overall: 101\n"))
	require.Error(t, err)
	_, err = config.LoadBytes([]byte(base + "models:\n  m1:\n    scores:\n      coding: -1\n"))
	require.Error(t, err)

	// Too many tags rejected.
	_, err = config.LoadBytes([]byte(base + "models:\n  m1:\n    tags: [a, b, c, d, e, f, g]\n"))
	require.Error(t, err)
}

func TestMaxConcurrentRequestsValidation(t *testing.T) {
	base := "upstream:\n  url: http://127.0.0.1:8000\nusers:\n  a:\n    name: A\n    role: admin\nclients:\n  c:\n    user: a\n    key: k\n"
	cfg, err := config.LoadBytes([]byte(base))
	require.NoError(t, err)
	require.Equal(t, 0, cfg.Upstream.MaxConcurrentRequests)

	cfg, err = config.LoadBytes(
		[]byte(
			"upstream:\n  url: http://127.0.0.1:8000\n  max_concurrent_requests: 6\nusers:\n  a:\n    name: A\n    role: admin\nclients:\n  c:\n    user: a\n    key: k\n",
		),
	)
	require.NoError(t, err)
	require.Equal(t, 6, cfg.Upstream.MaxConcurrentRequests)

	_, err = config.LoadBytes(
		[]byte(
			"upstream:\n  url: http://127.0.0.1:8000\n  max_concurrent_requests: -1\nusers:\n  a:\n    name: A\n    role: admin\nclients:\n  c:\n    user: a\n    key: k\n",
		),
	)
	require.Error(t, err)
}

func TestRemovedKeysAreRejected(t *testing.T) {
	raw := "upstream:\n  url: http://127.0.0.1:8000\nusers:\n  a:\n    name: A\n    role: member\nclients:\n  c1:\n    user: a\n    key: k1\n"
	_, err := config.LoadBytes([]byte(raw))
	require.NoError(t, err)

	for key, extra := range map[string]string{
		"auto_reserve":          "    auto_reserve: true\n",
		"auto_reserve_cooldown": "policy:\n  auto_reserve_cooldown: 10m\n",
		"drain_retry_timeout":   "policy:\n  drain_retry_timeout: 1m\n",
	} {
		_, err := config.LoadBytes([]byte(raw + extra))
		require.ErrorContains(t, err, key)
	}
}

func FuzzLoadBytes(f *testing.F) {
	f.Add(
		[]byte(
			"upstream:\n  url: http://127.0.0.1:8000\nusers:\n  a:\n    name: A\n    role: admin\nclients:\n  c:\n    user: a\n    key: k\n",
		),
	)
	f.Add(
		[]byte(
			"trusted_proxy_listen: \"127.0.0.1:8081\"\ntrusted_header: \"Tailscale-User-Login\"\nupstream:\n  url: http://127.0.0.1:8000\nusers:\n  a:\n    name: A\n    role: admin\nclients:\n  c:\n    user: a\n    identity: a@example.com\n",
		),
	)
	f.Add([]byte("not: [valid: yaml"))
	f.Add(
		[]byte(
			"upstream:\n  url: http://127.0.0.1:8000\nusers:\n  a:\n    name: A\n    role: admin\nclients:\n  c:\n    user: a\n    key: k\nmodels:\n  m1:\n    tags: [fast]\n    scores:\n      overall: 80\n",
		),
	)
	f.Add(
		[]byte(
			"upstream:\n  url: http://127.0.0.1:8000\n  default_model_kind: chat\nupstreams:\n  images:\n    url: http://127.0.0.1:8001\n    default_model_kind: image\nusers:\n  a:\n    name: A\n    role: admin\nclients:\n  c:\n    user: a\n    key: k\nmodels:\n  m1:\n    kind: decision\n    tags: [fast]\n    scores:\n      overall: 80\n",
		),
	)
	f.Add(
		[]byte(
			"upstream:\n  url: http://127.0.0.1:8000\n  default_model_kind: chat\nupstreams:\n  images:\n    url: http://127.0.0.1:8001\n    default_model_kind: image\nusers:\n  a:\n    name: A\n    role: admin\nclients:\n  c:\n    user: a\n    key: k\n    model_kinds: [VLM, chat, stt, tts]\nmodels:\n  m1:\n    kind: decision\n    tags: [fast]\n    scores:\n      overall: 80\n",
		),
	)
	f.Add(
		[]byte(
			"upstream:\n  url: http://127.0.0.1:8000\nusers:\n  a:\n    name: A\n    role: admin\nclients:\n  c:\n    user: a\n    key: k\n    model_kinds: [bogus]\n",
		),
	)
	f.Add([]byte(""))

	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = config.LoadBytes(data)
	})
}

func FuzzNormalizeModelKind(f *testing.F) {
	for _, seed := range []string{"", "chat", "vlm", "llm", "audio_stt", "audio_tts", "embedding", "reranker", "decision", "image", "unknown"} {
		f.Add(seed)
	}

	valid := map[string]bool{
		"":                                true,
		string(config.ModelKindChat):      true,
		string(config.ModelKindEmbedding): true,
		string(config.ModelKindImage):     true,
		string(config.ModelKindAudio):     true,
		string(config.ModelKindRerank):    true,
		string(config.ModelKindDecision):  true,
	}

	f.Fuzz(func(t *testing.T, raw string) {
		got := config.NormalizeModelKind(raw)
		require.True(t, valid[got], "unexpected normalized kind %q for %q", got, raw)
	})
}

func TestMultipleUpstreamsConfig(t *testing.T) {
	cfg, err := config.LoadBytes([]byte(`
upstream:
  name: llm
  type: omlx
  url: http://127.0.0.1:8000
  strip_model_prefixes: [local/]
  header_timeout: 2m
upstreams:
  img_b:
    url: http://127.0.0.1:8002
    api_key: sk-img
    default_model_kind: image
  img_a:
    name: image-a
    url: http://127.0.0.1:8001
    default_model_kind: IMAGE
users:
  a:
    name: A
    role: admin
clients:
  c:
    user: a
    key: k
`))
	require.NoError(t, err)
	resolved := cfg.ResolvedUpstreams()
	require.Len(t, resolved, 3)
	require.Equal(t, "default", resolved[0].ID)
	require.Equal(t, "img_a", resolved[1].ID)
	require.Equal(t, "image-a", resolved[1].Config.Name)
	require.Equal(t, "image", resolved[1].Config.DefaultModelKind)
	require.Equal(t, 2*time.Minute, resolved[1].Config.HeaderTimeout)
	require.Equal(t, []string{"local/"}, resolved[1].Config.StripModelPrefixes)
	require.Equal(t, "img_b", resolved[2].ID)
	require.Equal(t, "img_b", resolved[2].Config.Name)

	// Invalid upstream ID rejected.
	_, err = config.LoadBytes([]byte(`
upstreams:
  Bad-ID:
    url: http://127.0.0.1:8001
users:
  a:
    name: A
    role: admin
clients:
  c:
    user: a
    key: k
`))
	require.Error(t, err)

	// Duplicate "default" ID rejected when upstream.url is set.
	_, err = config.LoadBytes([]byte(`
upstream:
  url: http://127.0.0.1:8000
upstreams:
  default:
    url: http://127.0.0.1:8001
users:
  a:
    name: A
    role: admin
clients:
  c:
    user: a
    key: k
`))
	require.Error(t, err)

	// Invalid retry_on_status rejected on named upstream.
	_, err = config.LoadBytes([]byte(`
upstreams:
  img:
    url: http://127.0.0.1:8001
    retry_on_status: [200]
users:
  a:
    name: A
    role: admin
clients:
  c:
    user: a
    key: k
`))
	require.Error(t, err)

	// Global-only key rejected on named upstream.
	_, err = config.LoadBytes([]byte(`
upstreams:
  img:
    url: http://127.0.0.1:8001
    max_concurrent_requests: 1
users:
  a:
    name: A
    role: admin
clients:
  c:
    user: a
    key: k
`))
	require.Error(t, err)

	// Invalid default_model_kind rejected.
	_, err = config.LoadBytes([]byte(`
upstream:
  url: http://127.0.0.1:8000
  default_model_kind: teleport
users:
  a:
    name: A
    role: admin
clients:
  c:
    user: a
    key: k
`))
	require.Error(t, err)
}

func TestStorageConfigAndParseDuration(t *testing.T) {
	base := `
upstream:
  url: http://127.0.0.1:8000
users:
  a:
    name: A
    role: admin
clients:
  c:
    user: a
    key: k
`
	// Default storage is in-memory with 30d retention.
	defCfg, err := config.LoadBytes([]byte(base))
	require.NoError(t, err)
	require.Empty(t, defCfg.Storage.Path)
	require.Equal(t, 30*24*time.Hour, defCfg.Storage.Retention)

	// Disk path with day suffix retention.
	cfg, err := config.LoadBytes([]byte(base + `
storage:
  path: " /var/lib/kapi/events.db "
  retention: 14d12h
`))
	require.NoError(t, err)
	require.Equal(t, "/var/lib/kapi/events.db", cfg.Storage.Path)
	require.Equal(t, 14*24*time.Hour+12*time.Hour, cfg.Storage.Retention)

	// Standard Go duration and 0 (no pruning).
	cfgHours, err := config.LoadBytes([]byte(base + "storage:\n  retention: 720h\n"))
	require.NoError(t, err)
	require.Equal(t, 30*24*time.Hour, cfgHours.Storage.Retention)

	cfgZero, err := config.LoadBytes([]byte(base + "storage:\n  retention: 0s\n"))
	require.NoError(t, err)
	require.Zero(t, cfgZero.Storage.Retention)

	// Negative retention rejected.
	_, err = config.LoadBytes([]byte(base + "storage:\n  retention: -1d\n"))
	require.Error(t, err)

	// Path colliding with state_file rejected.
	_, err = config.LoadBytes([]byte(base + `
state_file: /var/lib/kapi/state.yaml
storage:
  path: /var/lib/kapi/./state.yaml
`))
	require.Error(t, err)

	// Invalid duration strings rejected.
	for _, bad := range []string{"", "d", "-d", "1.5d", "1d-2h", "9999999999d", "abc"} {
		_, err = config.ParseDuration(bad)
		require.Error(t, err, "expected error for %q", bad)
	}
}

func FuzzParseDuration(f *testing.F) {
	for _, seed := range []string{"", "0s", "10m", "720h", "30d", "1d12h", "-1d", "99999999999d", "1.5d", "abc"} {
		f.Add(seed)
	}

	f.Fuzz(func(_ *testing.T, raw string) {
		_, _ = config.ParseDuration(raw)
	})
}

func TestModelCapabilitiesAndLimitsConfig(t *testing.T) {
	base := `
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: alice
    key: sk-alice
`
	valid := base + `
models:
  coder:
    context_window: 131072
    max_output_tokens: 32768
    capabilities:
      tools: true
      reasoning: true
      vision: false
`
	cfg, err := config.LoadBytes([]byte(valid))
	require.NoError(t, err)
	mc := cfg.Models["coder"]
	require.NotNil(t, mc.ContextWindow)
	require.Equal(t, 131072, *mc.ContextWindow)
	require.NotNil(t, mc.MaxOutputTokens)
	require.Equal(t, 32768, *mc.MaxOutputTokens)
	require.NotNil(t, mc.Capabilities.Tools)
	require.True(t, *mc.Capabilities.Tools)
	require.NotNil(t, mc.Capabilities.Reasoning)
	require.True(t, *mc.Capabilities.Reasoning)
	require.NotNil(t, mc.Capabilities.Vision)
	require.False(t, *mc.Capabilities.Vision)

	merged := mc.Capabilities.MergeDefaults(config.ModelCapabilities{
		Tools:     new(false),
		Reasoning: new(true),
		Vision:    new(true),
	})
	require.True(t, *merged.Tools)
	require.True(t, *merged.Reasoning)
	require.False(t, *merged.Vision)

	filled := (config.ModelCapabilities{Vision: new(false)}).MergeDefaults(config.ModelCapabilities{
		Tools:     new(true),
		Reasoning: new(true),
		Vision:    new(true),
	})
	require.NotNil(t, filled.Tools)
	require.True(t, *filled.Tools)
	require.NotNil(t, filled.Reasoning)
	require.True(t, *filled.Reasoning)
	require.NotNil(t, filled.Vision)
	require.False(t, *filled.Vision)

	for _, tc := range []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "non-positive context_window",
			yaml: base + "models:\n  m:\n    context_window: 0\n",
			want: "context_window must be positive",
		},
		{
			name: "non-positive max_output_tokens",
			yaml: base + "models:\n  m:\n    max_output_tokens: -1\n",
			want: "max_output_tokens must be positive",
		},
		{
			name: "output exceeds context",
			yaml: base + "models:\n  m:\n    context_window: 8192\n    max_output_tokens: 16384\n",
			want: "must not exceed context_window",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := config.LoadBytes([]byte(tc.yaml))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestPolicyBudgetsConfig(t *testing.T) {
	base := `
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: alice
    key: sk-alice
`
	valid := base + `
policy:
  budgets:
    session:
      window: 5h
      max_active_time: 30m
    weekly:
      window: 7d
      max_active_time: 4h
      enforce: false
`
	cfg, err := config.LoadBytes([]byte(valid))
	require.NoError(t, err)
	require.Len(t, cfg.Policy.Budgets, 2)
	require.Equal(t, 5*time.Hour, cfg.Policy.Budgets["session"].Window)
	require.Equal(t, 30*time.Minute, cfg.Policy.Budgets["session"].MaxActiveTime)
	require.Equal(t, 7*24*time.Hour, cfg.Policy.MaxBudgetWindow())
	require.True(t, cfg.Policy.Budgets["session"].EnforcedFor(config.RoleMember))
	require.False(t, cfg.Policy.Budgets["session"].EnforcedFor(config.RoleAdmin))
	require.False(t, cfg.Policy.Budgets["weekly"].EnforcedFor(config.RoleMember))

	for _, tc := range []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "invalid id",
			yaml: base + "policy:\n  budgets:\n    Bad-ID:\n      window: 1h\n      max_active_time: 5m\n",
			want: "id must match",
		},
		{
			name: "window too short",
			yaml: base + "policy:\n  budgets:\n    short:\n      window: 30s\n      max_active_time: 5s\n",
			want: "whole number of minutes",
		},
		{
			name: "fractional minute window",
			yaml: base + "policy:\n  budgets:\n    frac:\n      window: 90s\n      max_active_time: 5s\n",
			want: "whole number of minutes",
		},
		{
			name: "non-positive limit",
			yaml: base + "policy:\n  budgets:\n    zero:\n      window: 1h\n      max_active_time: 0s\n",
			want: "must be positive",
		},
		{
			name: "retention shorter than window on disk",
			yaml: base + "storage:\n  path: /tmp/kapi-events.db\n  retention: 24h\npolicy:\n  budgets:\n    weekly:\n      window: 7d\n      max_active_time: 1h\n",
			want: "storage.retention",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := config.LoadBytes([]byte(tc.yaml))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestRedactURL(t *testing.T) {
	require.Empty(t, config.RedactURL(""))
	require.Equal(t, "[invalid-url]", config.RedactURL("http://[::1"))
	require.Equal(
		t,
		"http://redacted@127.0.0.1:8000/v1",
		config.RedactURL("http://alice:hunter2@127.0.0.1:8000/v1?token=secret#frag"),
	)
	require.Equal(
		t,
		"http://redacted@127.0.0.1:8000/v1",
		config.RedactURL("http://sk-token-only@127.0.0.1:8000/v1?token=secret"),
	)
	require.Equal(
		t,
		"https://redacted@example.com/models/{id}?tab=overview",
		config.RedactURLKeepQuery("https://user:pass@example.com/models/{id}?tab=overview"),
	)
	require.Equal(
		t,
		"https://grafana.example/d/kapi?orgId=2&var-user=alice#panel-2",
		config.RedactURLKeepQuery("https://grafana.example/d/kapi?orgId=2&var-user=alice#panel-2"),
	)
	require.NotContains(t, config.RedactURLKeepQuery("https://user:pass@example.com/models/{id}?tab=overview"), "pass")
}

func TestTrustedAutoProvisionAndNameHeaderConfig(t *testing.T) {
	base := `
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: alice
    key: sk-alice
`
	trusted := base + `
trusted_proxy_listen: 127.0.0.1:8081
trusted_header: Tailscale-User-Login
`

	// Default is disabled.
	cfg, err := config.LoadBytes([]byte(base))
	require.NoError(t, err)
	require.Equal(t, config.TrustedAutoProvisionDisabled, cfg.TrustedAutoProvision)

	// Valid allow and paused with valid name header.
	for _, mode := range []string{"disabled", "allow", "paused"} {
		cfg, err = config.LoadBytes(
			[]byte(trusted + "trusted_auto_provision: " + mode + "\ntrusted_name_header: Tailscale-User-Name\n"),
		)
		require.NoError(t, err, "mode=%s", mode)
		require.Equal(t, mode, cfg.TrustedAutoProvision)
		require.Equal(t, "Tailscale-User-Name", cfg.TrustedNameHeader)
	}

	for _, tc := range []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "invalid mode",
			yaml: trusted + "trusted_auto_provision: auto\n",
			want: "trusted_auto_provision must be",
		},
		{
			name: "mode without listener",
			yaml: base + "trusted_auto_provision: allow\n",
			want: "trusted_auto_provision requires trusted_proxy_listen",
		},
		{
			name: "name header without listener",
			yaml: base + "trusted_name_header: Tailscale-User-Name\n",
			want: "trusted_name_header requires trusted_proxy_listen",
		},
		{
			name: "invalid name header",
			yaml: trusted + "trusted_name_header: \"Bad Header\"\n",
			want: "not a valid HTTP header name",
		},
		{
			name: "disallowed name header",
			yaml: trusted + "trusted_name_header: Authorization\n",
			want: "not allowed as a display name header",
		},
		{
			name: "duplicate name header",
			yaml: trusted + "trusted_name_header: tailscale-user-login\n",
			want: "must be distinct",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := config.LoadBytes([]byte(tc.yaml))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestClientModelKindsValidationAndNormalization(t *testing.T) {
	base := "upstream:\n  url: http://127.0.0.1:8000\nusers:\n  a:\n    name: A\n    role: admin\nclients:\n  c:\n    user: a\n    key: k\n"

	t.Run("omitted stays nil", func(t *testing.T) {
		cfg, err := config.LoadBytes([]byte(base))
		require.NoError(t, err)
		require.Nil(t, cfg.Clients["c"].ModelKinds)
	})

	t.Run("empty list stays nil", func(t *testing.T) {
		cfg, err := config.LoadBytes([]byte(base + "    model_kinds: []\n"))
		require.NoError(t, err)
		require.Nil(t, cfg.Clients["c"].ModelKinds)
	})

	t.Run("aliases normalized sorted and deduplicated", func(t *testing.T) {
		cfg, err := config.LoadBytes(
			[]byte(base + "    model_kinds: [VLM, chat, stt, tts, \"  reranker  \", embedding]\n"),
		)
		require.NoError(t, err)
		require.Equal(t, []string{"audio", "chat", "embedding", "rerank"}, cfg.Clients["c"].ModelKinds)
	})

	t.Run("invalid kind rejected", func(t *testing.T) {
		_, err := config.LoadBytes([]byte(base + "    model_kinds: [caht]\n"))
		require.ErrorContains(t, err, `clients.c.model_kinds: unsupported kind "caht"`)
	})

	t.Run("blank kind rejected", func(t *testing.T) {
		_, err := config.LoadBytes([]byte(base + "    model_kinds: [\"   \"]\n"))
		require.ErrorContains(t, err, "clients.c.model_kinds: unsupported kind")
	})
}
