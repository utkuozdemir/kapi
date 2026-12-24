package proxy

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func FuzzParseDiscoveredModels(f *testing.F) {
	f.Add([]byte(`{"object":"list","data":[{"id":"m1","model_type":"vlm","max_model_len":131072}]}`), "llm")
	f.Add([]byte(`{"data":[{"id":"m2","context_window":65536,"max_model_len":131072}]}`), "llm")
	f.Add([]byte(`{"data":[{"id":"m3","context_window":-1,"max_model_len":-5}]}`), "llm")
	f.Add([]byte(`{"data":[{"id":"s1","model_type":"audio_stt"},{"id":"d1","type":"decision"}]}`), "llm")
	f.Add([]byte(`{"data":[{"id":"i1"}]}`), "images")
	f.Add([]byte(`{"data":[{"id":"r1","status":{"value":"loaded"}},{"id":"r2","status":"ready"}]}`), "llama")
	f.Add([]byte(`{invalid`), "llm")
	f.Add([]byte(`null`), "llm")

	validKinds := map[string]bool{
		"":                                true,
		string(config.ModelKindChat):      true,
		string(config.ModelKindEmbedding): true,
		string(config.ModelKindImage):     true,
		string(config.ModelKindAudio):     true,
		string(config.ModelKindRerank):    true,
		string(config.ModelKindDecision):  true,
	}

	f.Fuzz(func(t *testing.T, data []byte, upstreamID string) {
		items := parseRawModelItems(data, upstreamID)
		models, err := parseDiscoveredModels(data, upstreamID)
		if err != nil {
			return
		}

		for _, m := range models {
			require.True(t, strings.HasPrefix(m.ID, upstreamID+"/"), m.ID)
			require.Contains(t, items, m.ID)
			require.True(t, validKinds[m.Kind], "unexpected kind %q", m.Kind)
			require.GreaterOrEqual(t, m.ContextWindow, 0)
			switch m.LoadState {
			case "", policy.ModelStateLoaded, policy.ModelStateLoading, policy.ModelStateUnloaded:
			default:
				t.Fatalf("unexpected load state %q", m.LoadState)
			}
		}
	})
}

func TestParseDiscoveredModelsContextWindow(t *testing.T) {
	t.Parallel()

	raw := []byte(`{"data":[
		{"id":"prefers-ctx","model_type":"vlm","context_window":65536,"max_model_len":131072},
		{"id":"falls-back","model_type":"vlm","max_model_len":262144},
		{"id":"negative","model_type":"llm","context_window":-10,"max_model_len":-20},
		{"id":"absent","model_type":"embedding"},
		{"id":"router","context_length":4096},
		{"id":"loaded","meta":{"n_ctx":2048}}
	]}`)

	got, err := parseDiscoveredModels(raw, "mac")
	require.NoError(t, err)
	require.Len(t, got, 6)
	require.Equal(t, 65536, got[0].ContextWindow)
	require.Equal(t, 262144, got[1].ContextWindow)
	require.Equal(t, 0, got[2].ContextWindow)
	require.Equal(t, 0, got[3].ContextWindow)
	require.Equal(t, 4096, got[4].ContextWindow)
	require.Equal(t, 2048, got[5].ContextWindow)

	for _, m := range got {
		require.Equal(t, m.ID == "mac/falls-back", m.ContextFixed, m.ID)
	}
}

func FuzzModelsFilterByKind(f *testing.F) {
	f.Add("chat", "chat,embedding", "llm", true)
	f.Add("embed-1", "chat", "embedding", true)
	f.Add("no-kind", "chat", "", true)
	f.Add("no-kind", "", "", false)
	f.Add("audio-1", "audio,chat", "audio_tts", true)
	f.Add(" ", "chat", "embedding", true)
	f.Add("padded ", "chat", "embedding", true)

	f.Fuzz(func(t *testing.T, modelID, clientKindsCSV, discoveredKind string, isAdmin bool) {
		if modelID == "" {
			return
		}

		cfg := config.Default()
		SetUpstream(&cfg, config.UpstreamConfig{URL: "http://127.0.0.1:8000"})
		cfg.Users = map[string]config.UserConfig{
			"u": {Name: "U", Role: config.RoleAdmin},
		}
		cfg.Clients = map[string]config.ClientConfig{
			"c": {User: "u", Key: "sk-test"},
		}

		eng, err := policy.New(cfg, "", time.Now)
		require.NoError(t, err)

		normDisc := config.NormalizeModelKind(discoveredKind)
		dm := policy.DiscoveredModel{ID: "mac/" + modelID, Kind: normDisc}
		eng.UpdateDiscoveredModelsWithMeta([]policy.DiscoveredModel{dm})

		srv, err := New(cfg, eng, nil, nil, slog.New(slog.DiscardHandler))
		require.NoError(t, err)

		var kinds []string
		if clientKindsCSV != "" {
			for _, part := range splitNonEmpty(clientKindsCSV) {
				if norm := config.NormalizeModelKind(part); norm != "" {
					kinds = append(kinds, norm)
				}
			}
		}

		role := config.RoleMember
		if isAdmin {
			role = config.RoleAdmin
		}
		cl := clientEntry{id: "c", userID: "u", role: role, modelKinds: kinds}

		srv.lastModels["mac"] = upstreamModels{
			models:   []policy.DiscoveredModel{dm},
			rawItems: map[string]json.RawMessage{dm.ID: json.RawMessage(`{"id":"m"}`)},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, modelsPath, nil)
		items, ok := srv.modelItems(httptest.NewRecorder(), req, cl, "")
		require.True(t, ok)
		one, ok := srv.modelItems(httptest.NewRecorder(), req, cl, dm.ID)
		require.True(t, ok)
		require.Equal(t, items, one)

		expectedKind := normDisc
		if expectedKind == "" {
			expectedKind = string(config.ModelKindChat)
		}
		wantIncluded := len(kinds) == 0 || slices.Contains(kinds, expectedKind)
		if !wantIncluded {
			require.Empty(t, items)
		}
	})
}

func splitNonEmpty(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ',' {
			if i > start {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	return out
}
