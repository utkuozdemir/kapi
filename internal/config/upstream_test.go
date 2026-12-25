package config_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

func TestOffersModel(t *testing.T) {
	for _, tc := range []struct {
		patterns []string
		name     string
		want     bool
	}{
		{nil, "anything", true},
		{[]string{"gpt-6"}, "gpt-6", true},
		{[]string{"gpt-6"}, "gpt-6-mini", false},
		{[]string{"anthropic/*"}, "anthropic/claude-haiku-5.5", true},
		{[]string{"anthropic/*"}, "openai/gpt-6", false},
		{[]string{"*:free"}, "qwen/qwen4:free", true},
		{[]string{"*QWEN*"}, "alibaba/Qwen4-8B", true},
		{[]string{"a*a"}, "a", false},
		{[]string{"a*b*c"}, "a/x/b/c", true},
		{[]string{"a*b*c"}, "acb", false},
		{[]string{"*"}, "a/b", true},
		{[]string{"openai/*", "~x"}, "~x", true},
	} {
		require.Equal(
			t,
			tc.want,
			config.UpstreamConfig{Models: tc.patterns}.OffersModel(tc.name),
			"%q %q",
			tc.patterns,
			tc.name,
		)
	}
}

func TestAPIBase(t *testing.T) {
	for raw, want := range map[string]string{
		"http://127.0.0.1:8000":                                    "http://127.0.0.1:8000/v1",
		"http://127.0.0.1:8000/":                                   "http://127.0.0.1:8000/v1",
		"http://127.0.0.1:8000/v1/":                                "http://127.0.0.1:8000/v1",
		"https://openrouter.ai/api/v1":                             "https://openrouter.ai/api/v1",
		"https://generativelanguage.googleapis.com/v1beta/openai/": "https://generativelanguage.googleapis.com/v1beta/openai",
	} {
		got, err := config.APIBase(raw)
		require.NoError(t, err)
		require.Equal(t, want, got.String())
	}
}

func TestProviderNeedsNoURL(t *testing.T) {
	cfg, err := config.LoadBytes(
		[]byte("upstreams: {or: {type: openrouter, models: [' openai/* ', 'openai/*'], default_member_access: deny}}"),
	)
	require.NoError(t, err)
	require.Equal(t, "https://openrouter.ai/api/v1", cfg.Upstreams["or"].URL)
	require.Equal(t, []string{"openai/*"}, cfg.Upstreams["or"].Models)
}

func TestIDFromName(t *testing.T) {
	require.Equal(t, "mac_studio", config.IDFromName("  Mac Studio! "))
	require.Empty(t, config.IDFromName("李雷"))
}

func TestSameAddress(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"http://mac:8000", "http://MAC:8000/v1/", true},
		{"https://ai.example.com", "https://ai.example.com:443/v1", true},
		{"http://mac", "http://mac:80", true},
		{"http://mac", "https://mac", false},
		{"http://mac:8000", "http://mac:8001", false},
		{"http://[::1]:80", "http://[::1]", true},
	} {
		require.Equal(t, tc.want, config.UpstreamConfig{URL: tc.a}.SameAddress(config.UpstreamConfig{URL: tc.b}), tc.a)
	}
}
