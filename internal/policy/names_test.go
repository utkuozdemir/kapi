package policy_test

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func namesEngine(tb testing.TB, defaults ...string) *policy.Engine {
	tb.Helper()

	cfg := testConfig()
	cfg.Upstreams = map[string]config.UpstreamConfig{
		"mac":     {URL: "http://127.0.0.1:8000", Type: "omlx"},
		"desktop": {URL: "http://127.0.0.1:11434", Type: "ollama"},
		"openai":  {URL: "https://ai.example.com"},
		"off":     {URL: "http://127.0.0.1:8003"},
	}
	cfg.DefaultUpstreams = defaults
	cfg.StripModelPrefixes = []string{"local/", "mac-studio/", "openai/"}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(tb, err)
	for _, id := range []string{"mac", "desktop", "openai"} {
		eng.RecordUpstreamHealth(id, true, 1, "")
	}
	eng.RecordUpstreamHealth("off", false, 0, "connection refused")
	eng.UpdateDiscoveredModels([]string{
		"mac/qwen", "mac/org/model", "mac/openai/gpt-oss", "mac/only-mac",
		"desktop/qwen", "desktop/llama:latest", "desktop/coder:30b",
		"openai/gpt", "openai/mac/qwen",
	})

	return eng
}

func TestLookupModel(t *testing.T) {
	eng := namesEngine(t, "mac", "desktop")

	for _, tt := range []struct {
		name, want string
		wantErr    error
	}{
		{name: "mac/qwen", want: "mac/qwen"},
		{name: "desktop/qwen", want: "desktop/qwen"},
		{name: "openai/gpt", want: "openai/gpt"},
		{name: "qwen", want: "mac/qwen"},
		{name: "org/model", want: "mac/org/model"},
		{name: "coder:30b", want: "desktop/coder:30b"},

		// Ollama adds the tag, the other servers do not have one.
		{name: "llama", want: "desktop/llama:latest"},
		{name: "desktop/llama", want: "desktop/llama:latest"},
		{name: "desktop/coder", wantErr: policy.ErrUnknownModel},
		{name: "mac/llama", wantErr: policy.ErrUnknownModel},

		// A full name never leads to another upstream.
		{name: "openai/gpt-oss", wantErr: policy.ErrUnknownModel},
		{name: "mac/openai/gpt-oss", want: "mac/openai/gpt-oss"},
		{name: "mac/gpt", wantErr: policy.ErrUnknownModel},
		{name: "openai/coder:30b", wantErr: policy.ErrUnknownModel}, // openai/ is also a prefix
		{name: "off/qwen", wantErr: policy.ErrUpstreamUnknown},

		// A short name leads only to the default upstreams.
		{name: "gpt", wantErr: policy.ErrUnknownModel},

		// One prefix is removed, once.
		{name: "mac-studio/qwen", want: "mac/qwen"},
		{name: "local/desktop/qwen", want: "desktop/qwen"},
		{name: "local/local/qwen", wantErr: policy.ErrUnknownModel},
		{name: "local/mac-studio/qwen", wantErr: policy.ErrUnknownModel},

		{name: "", wantErr: policy.ErrUnknownModel},
		{name: "mac/", wantErr: policy.ErrUnknownModel},
		{name: "/qwen", wantErr: policy.ErrUnknownModel},
		{name: "MAC/qwen", wantErr: policy.ErrUnknownModel},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := eng.LookupModel("alice", tt.name)
			require.ErrorIs(t, err, tt.wantErr)
			require.Equal(t, tt.want, got)
		})
	}

	_, err := namesEngine(t).LookupModel("alice", "qwen")
	require.ErrorIs(t, err, policy.ErrUnknownModel, "without default upstreams, only full names work")

	eng = namesEngine(t, "off", "mac")
	got, err := eng.LookupModel("alice", "qwen")
	require.NoError(t, err)
	require.Equal(t, "mac/qwen", got)
	_, err = eng.LookupModel("alice", "typo")
	require.ErrorIs(t, err, policy.ErrUpstreamUnknown, "off could have this model")
}

func TestLookupModelOfMember(t *testing.T) {
	eng := namesEngine(t, "off", "mac")
	require.NoError(t, eng.SetModelMemberEnabled("mac/only-mac", true))

	got, err := eng.LookupModel("bob", "only-mac")
	require.NoError(t, err)
	require.Equal(t, "mac/only-mac", got)
	for _, name := range []string{"qwen", "mac/qwen", "local/desktop/qwen"} {
		_, err = eng.LookupModel("bob", name)
		require.ErrorIs(t, err, policy.ErrModelNotAllowed, name)
	}
	_, err = eng.LookupModel("bob", "off/x")
	require.ErrorIs(t, err, policy.ErrUnknownModel, "bob must not learn that there is an upstream which is off")
}

func TestLookupModelOfUpstreamWhichHasNotAnswered(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.yaml")
	cfg := testConfig()
	cfg.Upstreams = map[string]config.UpstreamConfig{"desktop": {URL: "http://127.0.0.1:11434", Type: "ollama"}}
	eng, err := policy.New(cfg, statePath, time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"desktop/llama:latest"})
	require.NoError(t, eng.SetModelMemberEnabled("desktop/llama:latest", true))

	eng, err = policy.New(cfg, statePath, time.Now)
	require.NoError(t, err)
	_, err = eng.LookupModel("bob", "desktop/llama")
	require.ErrorIs(t, err, policy.ErrUpstreamUnknown, "bob can use this model")
	_, err = eng.LookupModel("bob", "desktop/other")
	require.ErrorIs(t, err, policy.ErrUnknownModel)
}

func TestModelName(t *testing.T) {
	eng := namesEngine(t, "mac", "desktop")
	for id, want := range map[string]string{
		"mac/qwen":             "qwen",
		"mac/org/model":        "org/model",
		"mac/openai/gpt-oss":   "mac/openai/gpt-oss", // openai/gpt-oss is a full name
		"desktop/qwen":         "desktop/qwen",       // qwen leads to mac
		"desktop/llama:latest": "llama:latest",
		"openai/gpt":           "openai/gpt",
	} {
		require.Equal(t, want, eng.ModelName(id))
	}

	names := eng.Snapshot().ModelShortNames
	require.Equal(t, "qwen", names["mac/qwen"])
	require.NotContains(t, names, "desktop/qwen")
}

func FuzzLookupModel(f *testing.F) {
	for _, name := range []string{"qwen", "mac/qwen", "local/desktop/qwen", "off/x", "llama", "//", "openai/mac/qwen"} {
		f.Add(name)
	}
	eng := namesEngine(f, "mac", "desktop")
	require.NoError(f, eng.SetModelMemberEnabled("mac/qwen", true))
	models := eng.Snapshot().DiscoveredModels

	f.Fuzz(func(t *testing.T, name string) {
		ofBob, err := eng.LookupModel("bob", name)
		require.Equal(t, err == nil, ofBob == "mac/qwen", "bob can use only this model")

		id, err := eng.LookupModel("alice", name)
		if err != nil {
			require.Empty(t, id)
			require.True(t, errors.Is(err, policy.ErrUnknownModel) || errors.Is(err, policy.ErrUpstreamUnknown))

			return
		}
		require.True(t, slices.Contains(models, id))
		if upstreamID, _, ok := strings.Cut(
			name,
			"/",
		); ok &&
			slices.Contains([]string{"mac", "desktop", "openai"}, upstreamID) {
			require.True(t, strings.HasPrefix(id, upstreamID+"/"), "a full name stays on its upstream")
		}

		// The name which clients get leads back to the same model.
		again, err := eng.LookupModel("alice", eng.ModelName(id))
		require.NoError(t, err)
		require.Equal(t, id, again)
	})
}

func TestAccessToAModelWhichIsNotOffered(t *testing.T) {
	cfg := testConfig()
	cfg.Policy.DefaultMemberAccess = config.MemberAccessDeny
	statePath := filepath.Join(t.TempDir(), "state.yaml")
	eng, err := policy.New(cfg, statePath, time.Now)
	require.NoError(t, err)
	require.False(t, eng.CanUseAnyUpstream("bob"))
	eng.UpdateDiscoveredModels([]string{"mac/qwen"})
	require.NoError(t, eng.SetModelMemberEnabled("mac/qwen", true))
	require.True(t, eng.CanUseAnyUpstream("bob"))

	cfg.Upstreams["mac"] = config.UpstreamConfig{URL: "http://127.0.0.1:8000", Models: []string{"llama"}}
	eng, err = policy.New(cfg, statePath, time.Now)
	require.NoError(t, err)
	require.False(t, eng.CanUseAnyUpstream("bob"))
	require.True(t, eng.CanUseAnyUpstream("alice"))
}
