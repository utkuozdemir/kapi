package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/fakebackend"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func TestParseOMLXStatusAliasAndUnknown(t *testing.T) {
	raw := []byte(`{
		"final_ceiling": 111669149696,
		"current_model_memory": 83117477720,
		"model_count": 3,
		"loaded_count": 1,
		"models": [
			{"id": "org/model-a-raw", "model_alias": "model-a", "loaded": true, "is_loading": false, "actual_size": 42000000000},
			{"id": "model-b", "loaded": false, "is_loading": true, "actual_size": 0},
			{"id": "model-c", "loaded": false, "is_loading": false, "actual_size": 0}
		]
	}`)

	rt, err := parseOMLXStatus(raw)
	require.NoError(t, err)
	require.NotNil(t, rt.MemoryUsedBytes)
	require.Equal(t, int64(83117477720), *rt.MemoryUsedBytes)
	require.NotNil(t, rt.MemoryLimitBytes)
	require.Equal(t, int64(111669149696), *rt.MemoryLimitBytes)
	require.False(t, rt.DefaultUnloaded)

	require.Equal(t, policy.ModelStateLoaded, rt.Models["model-a"].State)
	require.NotNil(t, rt.Models["model-a"].MemoryBytes)
	require.Equal(t, int64(42000000000), *rt.Models["model-a"].MemoryBytes)
	require.Equal(t, policy.ModelStateLoading, rt.Models["model-b"].State)
	require.Nil(t, rt.Models["model-b"].MemoryBytes)
	require.Equal(t, policy.ModelStateUnloaded, rt.Models["model-c"].State)
	_, hasRaw := rt.Models["org/model-a-raw"]
	require.False(t, hasRaw)
	t.Run("a zero resident size is not known yet", func(t *testing.T) {
		raw := []byte(`{"models":[
			{"id": "a", "loaded": false, "resident_estimated_size": 0, "estimated_size": 41},
			{"id": "b", "loaded": false, "resident_estimated_size": 40, "estimated_size": 41}
		]}`)
		rt, err := parseOMLXStatus(raw)
		require.NoError(t, err)
		require.EqualValues(t, 41, *rt.Models["a"].SizeBytes)
		require.EqualValues(t, 40, *rt.Models["b"].SizeBytes)
	})
	t.Run("missing loaded and is_loading stays unknown", func(t *testing.T) {
		raw := []byte(`{"models":[{"id":"mystery"}]}`)
		rt, err := parseOMLXStatus(raw)
		require.NoError(t, err)
		require.Empty(t, rt.Models)
	})
}

func TestParseOllamaPSSizeVRAMStrict(t *testing.T) {
	t.Run("preserves explicit zero vram", func(t *testing.T) {
		raw := []byte(`{
			"models": [
				{"name": "cpu-model:latest", "model": "cpu-model:latest", "size": 20000000000, "size_vram": 0},
				{"name": "gpu-model:7b", "model": "gpu-model:7b", "size": 6000000000, "size_vram": 5000000000}
			]
		}`)

		rt, err := parseOllamaPS(raw)
		require.NoError(t, err)
		require.True(t, rt.DefaultUnloaded)
		require.NotNil(t, rt.MemoryUsedBytes)
		require.Equal(t, int64(5000000000), *rt.MemoryUsedBytes)
		require.NotNil(t, rt.Models["cpu-model:latest"].MemoryBytes)
		require.Zero(t, *rt.Models["cpu-model:latest"].MemoryBytes)
		require.Equal(t, int64(5000000000), *rt.Models["gpu-model:7b"].MemoryBytes)
	})

	t.Run("empty list reports zero memory and default unloaded", func(t *testing.T) {
		rt, err := parseOllamaPS([]byte(`{"models":[]}`))
		require.NoError(t, err)
		require.True(t, rt.DefaultUnloaded)
		require.NotNil(t, rt.MemoryUsedBytes)
		require.Zero(t, *rt.MemoryUsedBytes)
		require.Empty(t, rt.Models)
	})

	t.Run("missing models array returns error", func(t *testing.T) {
		_, err := parseOllamaPS([]byte(`{"error":"backend unavailable"}`))
		require.Error(t, err)
	})

	t.Run("mixed size_vram omits aggregate sum and normalizes latest", func(t *testing.T) {
		raw := []byte(`{"models":[
			{"name":"llama3:latest","size_vram":8000000000},
			{"name":"qwen:7b"}
		]}`)
		rt, err := parseOllamaPS(raw)
		require.NoError(t, err)
		require.Nil(t, rt.MemoryUsedBytes)
		require.Equal(t, policy.ModelStateLoaded, rt.Models["llama3:latest"].State)
		require.Equal(t, policy.ModelStateLoaded, rt.Models["llama3"].State)
		require.NotNil(t, rt.Models["llama3"].MemoryBytes)
		require.Equal(t, int64(8000000000), *rt.Models["llama3"].MemoryBytes)
	})
}

func TestParseLMStudioModels(t *testing.T) {
	raw := []byte(`{
		"object": "list",
		"data": [
			{"id": "qwen-7b", "state": "loaded"},
			{"id": "llama-8b", "state": "not-loaded"}
		]
	}`)

	rt, err := parseLMStudioModels(raw)
	require.NoError(t, err)
	require.Equal(t, policy.ModelStateLoaded, rt.Models["qwen-7b"].State)
	require.Equal(t, policy.ModelStateUnloaded, rt.Models["llama-8b"].State)
	require.Nil(t, rt.MemoryUsedBytes)
	require.Nil(t, rt.MemoryLimitBytes)
}

func TestParseDiscoveredModelsLlamaCPPRouterStatus(t *testing.T) {
	raw := []byte(`{
		"object": "list",
		"data": [
			{"id": "m-loaded", "status": {"value": "loaded"}},
			{"id": "m-loading", "status": {"value": "loading"}},
			{"id": "m-cold", "status": {"value": "unloaded"}},
			{"id": "m-generic-str", "status": "ready"},
			{"id": "m-bad-value", "status": {"value": 123}}
		]
	}`)

	models, err := parseDiscoveredModels(raw, "mac")
	require.NoError(t, err)
	require.Len(t, models, 5)
	require.Equal(t, policy.ModelStateLoaded, models[0].LoadState)
	require.Equal(t, policy.ModelStateLoading, models[1].LoadState)
	require.Equal(t, policy.ModelStateUnloaded, models[2].LoadState)
	require.Empty(t, models[3].LoadState)
	require.Empty(t, models[4].LoadState)
}

func TestRuntimePolling(t *testing.T) {
	omlx := fakebackend.New(fakebackend.Config{
		Type:             "omlx",
		APIKey:           "secret-omlx",
		MemoryUsedBytes:  40 << 30,
		MemoryLimitBytes: 100 << 30,
		Models: []fakebackend.Model{
			{ID: "raw-shared", Alias: "shared", LoadState: "unloaded"},
			{ID: "omlx-only", LoadState: "loaded", MemoryBytes: 20 << 30},
		},
	})
	defer omlx.Close()

	ollama := fakebackend.New(fakebackend.Config{
		Type: "ollama",
		Models: []fakebackend.Model{
			{ID: "shared", LoadState: "loaded", MemoryBytes: 12 << 30},
			{ID: "ollama-cold", LoadState: "unloaded"},
		},
	})
	defer ollama.Close()

	lms := fakebackend.New(fakebackend.Config{
		Type: "lmstudio",
		Models: []fakebackend.Model{
			{ID: "lms-warm", LoadState: "loaded"},
		},
	})
	defer lms.Close()

	llama := fakebackend.New(fakebackend.Config{
		Type: "llamacpp",
		Models: []fakebackend.Model{
			{ID: "llama-router", LoadState: "loading"},
		},
	})
	defer llama.Close()

	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{
		"omlx_box":   {Type: "omlx", URL: omlx.URL, APIKey: "secret-omlx"},
		"ollama_box": {Type: "ollama", URL: ollama.URL},
		"lms_box":    {Type: "lmstudio", URL: lms.URL},
		"llama_box":  {Type: "llamacpp", URL: llama.URL},
	}
	cfg.Users = map[string]config.UserConfig{"admin": {Name: "Admin", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"c": {User: "admin", Key: "k"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	srv, err := New(cfg, eng, nil, nil, nil)
	require.NoError(t, err)

	ctx := t.Context()
	poll := func() {
		for _, target := range srv.upstreams {
			if runtimeEndpointPath(target.cfg.Type) != "" {
				srv.pollRuntimeOnce(ctx, target, "")
			}
		}
	}
	require.NoError(t, srv.RefreshModels(ctx))
	poll()

	states := func() map[string]policy.ModelLoadState {
		out := make(map[string]policy.ModelLoadState)
		for id, rt := range eng.Snapshot().ModelRuntime {
			out[id] = rt.State
		}

		return out
	}
	want := map[string]policy.ModelLoadState{
		"omlx_box/shared":        policy.ModelStateUnloaded,
		"omlx_box/omlx-only":     policy.ModelStateLoaded,
		"ollama_box/shared":      policy.ModelStateLoaded,
		"ollama_box/ollama-cold": policy.ModelStateUnloaded,
		"lms_box/lms-warm":       policy.ModelStateLoaded,
		"llama_box/llama-router": policy.ModelStateLoading,
	}
	require.Equal(t, want, states())

	// After a failed poll, the values of this upstream are unknown at once, but it stays healthy.
	omlx.SetStatusError(503)
	poll()
	delete(want, "omlx_box/shared")
	delete(want, "omlx_box/omlx-only")
	require.Equal(t, want, states())

	snap := eng.Snapshot()
	require.NotEmpty(t, snap.UpstreamRuntime["omlx_box"].Error)
	require.Nil(t, snap.UpstreamRuntime["omlx_box"].MemoryUsedBytes)
	for _, up := range snap.Upstreams {
		require.True(t, up.Healthy, up.ID)
	}
}

func FuzzParseOMLXStatus(f *testing.F) {
	f.Add(
		[]byte(
			`{"final_ceiling":100,"current_model_memory":40,"models":[{"id":"m1","model_alias":"a1","loaded":true,"is_loading":false,"actual_size":40}]}`,
		),
	)
	f.Add([]byte(`{}`))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = parseOMLXStatus(data)
	})
}

func FuzzParseOllamaPS(f *testing.F) {
	f.Add([]byte(`{"models":[{"name":"m1:latest","size":10,"size_vram":0}]}`))
	f.Add([]byte(`{"models":[]}`))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = parseOllamaPS(data)
	})
}

func FuzzParseLMStudioModels(f *testing.F) {
	f.Add(
		[]byte(
			`{"data":[{"id":"m1","type":"vlm","capabilities":["tool_use"],"state":"loaded"},{"id":"m2","state":"not-loaded"}]}`,
		),
	)
	f.Add([]byte(`{}`))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = parseLMStudioModels(data)
	})
}

func FuzzParseOllamaShow(f *testing.F) {
	f.Add(
		[]byte(
			`{"capabilities":["completion","tools","thinking"],"parameters":"num_ctx 8192","model_info":{"general.architecture":"qwen2","qwen2.context_length":32768}}`,
		),
	)
	f.Add([]byte(`{"capabilities":["embedding"],"model_info":{"bert.context_length":512}}`))
	f.Add([]byte(`{}`))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = parseOllamaShow(data)
	})
}

func TestRealBackendPayloads(t *testing.T) {
	t.Run("llamacpp single-model meta n_ctx", func(t *testing.T) {
		raw := []byte(
			`{"object":"list","data":[{"id":"/models/Qwen2.5-0.5B-Instruct-Q4_K_M.gguf","owned_by":"llamacpp","meta":{"n_ctx":2048,"n_ctx_train":32768}}]}`,
		)
		models, err := parseDiscoveredModels(raw, "mac")
		require.NoError(t, err)
		require.Len(t, models, 1)
		require.Equal(t, 2048, models[0].ContextWindow)
	})

	t.Run("llamacpp router context_length and status", func(t *testing.T) {
		raw := []byte(
			`{"object":"list","data":[{"id":"Qwen2.5-0.5B-Instruct-Q4_K_M","owned_by":"llamacpp","status":{"value":"unloaded"},"context_length":4096}]}`,
		)
		models, err := parseDiscoveredModels(raw, "mac")
		require.NoError(t, err)
		require.Len(t, models, 1)
		require.Equal(t, 4096, models[0].ContextWindow)
		require.Equal(t, policy.ModelStateUnloaded, models[0].LoadState)
	})

	t.Run("unfamiliar optional metadata shapes do not fail discovery", func(t *testing.T) {
		raw := []byte(`{"object":"list","data":[
			{"id":"weird-model","architecture":"llama","meta":"raw","context_length":"8192"},
			{"id":"good-model","context_window":4096}
		]}`)
		models, err := parseDiscoveredModels(raw, "mac")
		require.NoError(t, err)
		require.Len(t, models, 2)
		require.Equal(t, "mac/weird-model", models[0].ID)
		require.Zero(t, models[0].ContextWindow)
		require.Equal(t, "mac/good-model", models[1].ID)
		require.Equal(t, 4096, models[1].ContextWindow)
	})

	t.Run("ollama ps context_length and zero vram", func(t *testing.T) {
		raw := []byte(
			`{"models":[{"name":"qwen2.5:0.5b","model":"qwen2.5:0.5b","size":486067403,"size_vram":0,"context_length":4096,"runner":"llamacpp"}]}`,
		)
		rt, err := parseOllamaPS(raw)
		require.NoError(t, err)
		require.Equal(t, policy.ModelStateLoaded, rt.Models["qwen2.5:0.5b"].State)
		require.Equal(t, 4096, rt.Models["qwen2.5:0.5b"].ContextWindow)
		require.NotNil(t, rt.Models["qwen2.5:0.5b"].MemoryBytes)
		require.Zero(t, *rt.Models["qwen2.5:0.5b"].MemoryBytes)
	})

	t.Run("lmstudio v0 models type and context length", func(t *testing.T) {
		raw := []byte(`{"object":"list","data":[
			{"id":"smollm2-135m-instruct","type":"llm","state":"loaded","max_context_length":8192,"loaded_context_length":4096},
			{"id":"text-embedding-nomic-embed-text-v1.5","type":"embeddings","state":"not-loaded","max_context_length":2048}
		]}`)
		rt, err := parseLMStudioModels(raw)
		require.NoError(t, err)
		require.Equal(t, policy.ModelStateLoaded, rt.Models["smollm2-135m-instruct"].State)
		require.Equal(t, "chat", rt.Models["smollm2-135m-instruct"].Kind)
		require.Equal(t, 4096, rt.Models["smollm2-135m-instruct"].ContextWindow)
		require.Equal(t, policy.ModelStateUnloaded, rt.Models["text-embedding-nomic-embed-text-v1.5"].State)
		require.Equal(t, "embedding", rt.Models["text-embedding-nomic-embed-text-v1.5"].Kind)
		require.Zero(t, rt.Models["text-embedding-nomic-embed-text-v1.5"].ContextWindow)
	})

	t.Run("omlx vlm sets vision capability", func(t *testing.T) {
		raw := []byte(`{"object":"list","data":[{"id":"vlm-model","model_type":"vlm","context_window":32768}]}`)
		models, err := parseDiscoveredModels(raw, "mac")
		require.NoError(t, err)
		require.Len(t, models, 1)
		require.Equal(t, "chat", models[0].Kind)
		require.NotNil(t, models[0].Capabilities.Vision)
		require.True(t, *models[0].Capabilities.Vision)
		require.Nil(t, models[0].Capabilities.Tools)
	})

	t.Run("llamacpp input_modalities image sets vision capability", func(t *testing.T) {
		raw := []byte(
			`{"object":"list","data":[{"id":"vl-gguf","architecture":{"input_modalities":["text","image"],"output_modalities":["text"]},"meta":{"n_ctx":4096}}]}`,
		)
		models, err := parseDiscoveredModels(raw, "mac")
		require.NoError(t, err)
		require.Len(t, models, 1)
		require.Equal(t, 4096, models[0].ContextWindow)
		require.NotNil(t, models[0].Capabilities.Vision)
		require.True(t, *models[0].Capabilities.Vision)
	})

	t.Run("lmstudio vlm and tool_use capabilities", func(t *testing.T) {
		raw := []byte(
			`{"object":"list","data":[{"id":"vl-tool","type":"vlm","capabilities":["tool_use","thinking"],"state":"loaded","max_context_length":16384}]}`,
		)
		rt, err := parseLMStudioModels(raw)
		require.NoError(t, err)
		mr := rt.Models["vl-tool"]
		require.Equal(t, "chat", mr.Kind)
		require.NotNil(t, mr.Capabilities.Vision)
		require.True(t, *mr.Capabilities.Vision)
		require.NotNil(t, mr.Capabilities.Tools)
		require.True(t, *mr.Capabilities.Tools)
		require.NotNil(t, mr.Capabilities.Reasoning)
		require.True(t, *mr.Capabilities.Reasoning)
	})

	t.Run("ollama show qwen2.5:0.5b ignores training context_length", func(t *testing.T) {
		raw := []byte(`{
			"capabilities": ["completion", "tools"],
			"model_info": {
				"general.architecture": "qwen2",
				"qwen2.context_length": 32768
			}
		}`)
		meta, err := parseOllamaShow(raw)
		require.NoError(t, err)
		require.Equal(t, "chat", meta.Kind)
		require.Zero(t, meta.ContextWindow)
		require.NotNil(t, meta.Capabilities.Tools)
		require.True(t, *meta.Capabilities.Tools)
		require.Nil(t, meta.Capabilities.Vision)
		require.Nil(t, meta.Capabilities.Reasoning)
	})

	t.Run("ollama show all-minilm parameters num_ctx beats model_info", func(t *testing.T) {
		raw := []byte(`{
			"capabilities": ["embedding"],
			"parameters": "num_ctx                        256",
			"model_info": {
				"general.architecture": "bert",
				"bert.context_length": 512
			}
		}`)
		meta, err := parseOllamaShow(raw)
		require.NoError(t, err)
		require.Equal(t, "embedding", meta.Kind)
		require.Equal(t, 256, meta.ContextWindow)
		require.False(t, meta.Capabilities.HasAny())
	})
}

func TestOllamaShowCachingAndEnrichment(t *testing.T) {
	t.Parallel()

	var (
		mu          sync.Mutex
		showCalls   = make(map[string]int)
		modelsList  = []string{"qwen2.5:0.5b", "all-minilm:latest", "transient-fail"}
		failNextSet = map[string]bool{"transient-fail": true}
		psModels    = []map[string]any{
			{"name": "qwen2.5:0.5b", "size_vram": 500, "context_length": 4096},
		}
	)

	srvHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			mu.Lock()
			data := make([]map[string]any, 0, len(modelsList))
			for _, id := range modelsList {
				data = append(data, map[string]any{"id": id, "object": "model"})
			}
			mu.Unlock()
			if encErr := json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data}); encErr != nil {
				http.Error(w, encErr.Error(), http.StatusInternalServerError)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/ps":
			mu.Lock()
			copyPS := append([]map[string]any(nil), psModels...)
			mu.Unlock()
			if encErr := json.NewEncoder(w).Encode(map[string]any{"models": copyPS}); encErr != nil {
				http.Error(w, encErr.Error(), http.StatusInternalServerError)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/show":
			var req struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			showCalls[req.Model]++
			shouldFail := failNextSet[req.Model]
			mu.Unlock()
			if shouldFail {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			switch req.Model {
			case "qwen2.5:0.5b":
				_, _ = w.Write(
					[]byte(
						`{"capabilities":["completion","tools"],"model_info":{"general.architecture":"qwen2","qwen2.context_length":32768}}`,
					),
				)
			case "all-minilm:latest":
				_, _ = w.Write(
					[]byte(
						`{"capabilities":["embedding"],"parameters":"num_ctx 256","model_info":{"general.architecture":"bert","bert.context_length":512}}`,
					),
				)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srvHTTP.Close)

	cfg, err := config.LoadBytes([]byte(fmt.Sprintf(`
upstreams:
  mac:
    type: ollama
    url: %s
users:
  alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: alice
    key: sk-alice
`, srvHTTP.URL)))
	require.NoError(t, err)

	eng, err := policy.New(cfg, filepath.Join(t.TempDir(), "state.yaml"), nil)
	require.NoError(t, err)

	proxySrv, err := New(cfg, eng, nil, nil, nil)
	require.NoError(t, err)

	ctx := t.Context()
	require.NoError(t, proxySrv.RefreshModels(ctx))

	target := proxySrv.upstreams[0]
	require.Empty(t, proxySrv.pollRuntimeOnce(ctx, target, ""))

	snap := eng.Snapshot()
	// Loaded chat model keeps live /api/ps context_length (4096) and gains cached tools capability.
	require.Equal(t, policy.ModelStateLoaded, snap.ModelRuntime["mac/qwen2.5:0.5b"].State)
	require.Equal(t, "chat", snap.ModelKinds["mac/qwen2.5:0.5b"])
	require.Equal(t, 4096, snap.ModelContextWindows["mac/qwen2.5:0.5b"])
	require.NotNil(t, snap.ModelCapabilities["mac/qwen2.5:0.5b"].Tools)
	require.True(t, *snap.ModelCapabilities["mac/qwen2.5:0.5b"].Tools)

	// Unloaded embedding model gains kind and context_window from /api/show.
	require.Equal(t, policy.ModelStateUnloaded, snap.ModelRuntime["mac/all-minilm:latest"].State)
	require.Equal(t, "embedding", snap.ModelKinds["mac/all-minilm:latest"])
	require.Equal(t, 256, snap.ModelContextWindows["mac/all-minilm:latest"])

	// Second poll must not re-fetch cached models or retry backed-off failure immediately.
	require.Empty(t, proxySrv.pollRuntimeOnce(ctx, target, ""))
	mu.Lock()
	require.Equal(t, 1, showCalls["qwen2.5:0.5b"])
	require.Equal(t, 1, showCalls["all-minilm:latest"])
	require.Equal(t, 1, showCalls["transient-fail"])
	modelsList = []string{"qwen2.5:0.5b"}
	mu.Unlock()

	require.NoError(t, proxySrv.RefreshModels(ctx))
	require.Empty(t, proxySrv.pollRuntimeOnce(ctx, target, ""))

	_, kept := target.ollamaMeta["qwen2.5:0.5b"]
	_, pruned := target.ollamaMeta["all-minilm:latest"]
	require.True(t, kept)
	require.False(t, pruned)
}

func TestOllamaDefaultKindAndRoundRobinNoStarvation(t *testing.T) {
	t.Parallel()

	var (
		mu        sync.Mutex
		showCalls = make(map[string]int)
	)
	modelsList := []string{
		"fail-0", "fail-1", "fail-2", "fail-3",
		"fail-4", "fail-5", "fail-6", "fail-7",
		"embed-9",
	}

	srvHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			data := make([]map[string]any, 0, len(modelsList))
			for _, id := range modelsList {
				data = append(data, map[string]any{"id": id, "object": "model"})
			}
			if encErr := json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data}); encErr != nil {
				http.Error(w, encErr.Error(), http.StatusInternalServerError)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/ps":
			_, _ = w.Write([]byte(`{"models":[]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/show":
			var req struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			showCalls[req.Model]++
			mu.Unlock()
			if req.Model == "embed-9" {
				_, _ = w.Write([]byte(`{"capabilities":["embedding"],"parameters":"num_ctx 512"}`))
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srvHTTP.Close)

	cfg, err := config.LoadBytes([]byte(fmt.Sprintf(`
upstreams:
  mac:
    type: ollama
    url: %s
    default_model_kind: chat
users:
  alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: alice
    key: sk-alice
`, srvHTTP.URL)))
	require.NoError(t, err)

	eng, err := policy.New(cfg, filepath.Join(t.TempDir(), "state.yaml"), nil)
	require.NoError(t, err)

	proxySrv, err := New(cfg, eng, nil, nil, nil)
	require.NoError(t, err)

	ctx := t.Context()
	require.NoError(t, proxySrv.RefreshModels(ctx))

	target := proxySrv.upstreams[0]
	// Tick 1 hits first 8 failing models; tick 2 must advance past them to embed-9.
	require.Empty(t, proxySrv.pollRuntimeOnce(ctx, target, ""))
	require.Empty(t, proxySrv.pollRuntimeOnce(ctx, target, ""))

	mu.Lock()
	require.Equal(t, 1, showCalls["embed-9"])
	mu.Unlock()

	snap := eng.Snapshot()
	// Backend-detected embedding kind wins over default_model_kind: chat.
	require.Equal(t, "embedding", snap.ModelKinds["mac/embed-9"])
	require.Equal(t, 512, snap.ModelContextWindows["mac/embed-9"])
	// Unenriched models still fall back to default_model_kind: chat.
	require.Equal(t, "chat", snap.ModelKinds["mac/fail-0"])
}

func TestOllamaShowBatchTimeoutDoesNotPenalizeUnattemptedModels(t *testing.T) {
	t.Parallel()

	var (
		mu        sync.Mutex
		showCalls = make(map[string]int)
	)
	blockFirst := make(chan struct{})

	srvHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"m0"},{"id":"m1"},{"id":"m2"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/ps":
			_, _ = w.Write([]byte(`{"models":[]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/show":
			var req struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			showCalls[req.Model]++
			count := showCalls[req.Model]
			mu.Unlock()
			if req.Model == "m0" && count == 1 {
				select {
				case <-r.Context().Done():
					return
				case <-blockFirst:
				}
			}
			_, _ = w.Write([]byte(`{"capabilities":["embedding"],"parameters":"num_ctx 512"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srvHTTP.Close)
	t.Cleanup(func() { close(blockFirst) })

	cfg, err := config.LoadBytes([]byte(fmt.Sprintf(`
upstreams:
  mac:
    type: ollama
    url: %s
users:
  alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: alice
    key: sk-alice
`, srvHTTP.URL)))
	require.NoError(t, err)

	eng, err := policy.New(cfg, filepath.Join(t.TempDir(), "state.yaml"), nil)
	require.NoError(t, err)

	proxySrv, err := New(cfg, eng, nil, nil, nil)
	require.NoError(t, err)
	require.NoError(t, proxySrv.RefreshModels(t.Context()))

	target := proxySrv.upstreams[0]

	// Tick 1 cancels mid-batch while m0 is stalled, so m1 and m2 are never attempted.
	shortCtx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	proxySrv.pollRuntimeOnce(shortCtx, target, "")

	// Tick 2 runs immediately (within ollamaShowRetryTTL): m1 and m2 must NOT be in retry backoff.
	proxySrv.pollRuntimeOnce(t.Context(), target, "")

	mu.Lock()
	require.Equal(t, 1, showCalls["m1"], "unattempted model m1 must be fetched immediately on next tick")
	require.Equal(t, 1, showCalls["m2"], "unattempted model m2 must be fetched immediately on next tick")
	mu.Unlock()
}
