package proxy_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

// newProvider starts a provider with three models which gives the same answer to every request.
func newProvider(t *testing.T, status int, answer string) (*managedFixture, *atomic.Int64) {
	t.Helper()

	var requests atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[
				{"id":"org/cheap"},{"id":"org/other","architecture":{"output_modalities":["image","text"]}},{"id":"org/expensive"},{"id":"org/cheap:batch"},
				{"id":"org/vectors","architecture":{"output_modalities":["embeddings"]}},
				{"id":"org/voice","architecture":{"output_modalities":["speech"]}}]}`)

			return
		}
		requests.Add(1)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(up.Close)

	f := newManagedFixture(t, config.UpstreamConfig{
		Type: "openrouter", URL: up.URL, APIKey: "k",
		Models: []string{"org/cheap*", "org/other", "org/v*"},
	})
	require.NoError(t, f.srv.RefreshModels(t.Context()))

	return f, &requests
}

// A provider would run these models without asking kapi.
func TestEveryModelOfARequestIsChecked(t *testing.T) {
	t.Parallel()

	f, requests := newProvider(t, http.StatusOK, `{}`)
	for path, bodies := range map[string][]string{
		"/v1/chat/completions": {
			`"models":["org/other","%s"]`,
			`"tools":[{"type":"openrouter:advisor","parameters":{"model":"%s"}}]`,
			`"tools":[{"type":"openrouter:fusion","parameters":{"analysis_models":["org/other","%s"]}}]`,
			`"tools":[{"type":"openrouter:subagent","parameters":{"tools":[
				{"type":"openrouter:image_generation","parameters":{"model":"%s"}}]}}]`,
			`"plugins":[{"id":"fusion","analysis_models":["%s"]}]`,
		},
		"/v1/messages": {
			`"fallbacks":[{"model":"%s"}]`,
			`"tools":[{"type":"advisor_20260301","name":"advisor","model":"%s"}]`,
		},
	} {
		for _, body := range bodies {
			send := func(model string) *httptest.ResponseRecorder {
				return f.request(t, http.MethodPost, path,
					`{"model":"cloud/org/cheap",`+strings.ReplaceAll(body, "%s", model)+`}`, nil)
			}
			before := requests.Load()
			rec := send("org/expensive")
			require.Equal(t, http.StatusNotFound, rec.Code, body)
			require.Contains(t, rec.Body.String(), "org/expensive")
			require.Equal(t, before, requests.Load(), body)
			f.store.Flush()
			require.Equal(t, "cloud/org/cheap", f.store.Recent()[0].Model)
			require.Contains(t, f.store.Recent()[0].ReasonDetail, "org/expensive")

			require.Equal(t, http.StatusOK, send("org/other").Code, body)
			require.Equal(t, before+1, requests.Load(), body)
		}
	}

	// Tools of the client can have any parameters.
	rec := f.request(t, http.MethodPost, "/v1/chat/completions", `{"model":"cloud/org/cheap","fallbacks":"default",
		"tools":[{"type":"function","function":{"name":"f","parameters":{"properties":{"model":{"type":"string"}}}}}]}`, nil)
	require.Equal(t, http.StatusOK, rec.Code)
}

// OpenRouter would pick a model which kapi cannot check.
func TestToolsHaveToNameTheirModel(t *testing.T) {
	t.Parallel()

	f, requests := newProvider(t, http.StatusOK, `{}`)
	for tool, status := range map[string]int{
		`{"type":"openrouter:fusion"}`:                                                                   http.StatusBadRequest,
		`{"type":"openrouter:fusion","analysis_models":["org/other"]}`:                                   http.StatusBadRequest,
		`{"type":"openrouter:fusion","parameters":{"analysis_models":[]}}`:                               http.StatusBadRequest,
		`{"type":"openrouter:fusion","parameters":{"model":"org/other"}}`:                                http.StatusBadRequest,
		`{"type":"openrouter:advisor","parameters":{"name":"a"}}`:                                        http.StatusBadRequest,
		`{"type":"openrouter:image_generation","parameters":{"model":""}}`:                               http.StatusBadRequest,
		`{"type":"openrouter:subagent","parameters":{"tools":[{"type":"openrouter:image_generation"}]}}`: http.StatusBadRequest,
		// These run the main model or none.
		`{"type":"openrouter:subagent"}`:   http.StatusOK,
		`{"type":"openrouter:web_search"}`: http.StatusOK,
	} {
		before := requests.Load()
		rec := f.request(t, http.MethodPost, "/v1/chat/completions",
			`{"model":"cloud/org/cheap","tools":[`+tool+`]}`, nil)
		require.Equal(t, status, rec.Code, tool)
		require.Equal(t, status == http.StatusOK, requests.Load() > before, tool)
		if status == http.StatusBadRequest {
			require.Contains(t, rec.Body.String(), "in its parameters", tool)
		}
	}
}

func TestModelKindsOfOpenRouter(t *testing.T) {
	t.Parallel()

	f, _ := newProvider(t, http.StatusOK, `{}`)
	snap := f.eng.Snapshot()
	require.Equal(t,
		[]string{"cloud/org/cheap", "cloud/org/other", "cloud/org/vectors", "cloud/org/voice"}, snap.DiscoveredModels)
	require.Equal(t,
		map[string]string{"cloud/org/other": "chat", "cloud/org/vectors": "embedding", "cloud/org/voice": "audio"},
		snap.ModelKinds)
}

func TestErrorWithStatusOK(t *testing.T) {
	t.Parallel()

	const answer = `{"choices":[{"message":{"content":"par"},"error":{"code":502}}]}`
	f, _ := newProvider(t, http.StatusOK, strings.Replace(answer, "{", `{"user_id":"user_1",`, 1))
	rec := f.request(t, http.MethodPost, "/v1/chat/completions", `{"model":"cloud/org/cheap"}`, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, answer, rec.Body.String())

	f.store.Flush()
	events := f.store.Recent()
	require.Len(t, events, 1)
	require.Equal(t, http.StatusBadGateway, events[0].Status)
	require.Equal(t, "upstream_error", events[0].Reason)
}

func TestErrorsDoNotNameTheAccount(t *testing.T) {
	t.Parallel()

	f, _ := newProvider(t, http.StatusBadRequest, `{"error":{"message":"too hot"},"user_id":"user_1"}`)
	rec := f.request(t, http.MethodPost, "/v1/chat/completions", `{"model":"cloud/org/cheap"}`, nil)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.JSONEq(t, `{"error":{"message":"too hot"}}`, rec.Body.String())
}

func TestAudioAsJSON(t *testing.T) {
	t.Parallel()

	f, requests := newProvider(t, http.StatusOK, `{"text":"hi"}`)
	rec := f.request(t, http.MethodPost, "/v1/audio/transcriptions",
		`{"model":"cloud/org/voice","input_audio":{"data":"AA==","format":"wav"}}`, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, int64(1), requests.Load())
}

func TestProviderWithoutKeyDoesNotKeepDiscoveryRunning(t *testing.T) {
	t.Parallel()

	f := newManagedFixture(t, config.UpstreamConfig{Type: "openai"})
	require.False(t, f.srv.AllUpstreamsDiscovered())
	require.Error(t, f.srv.RefreshModels(t.Context()))
	require.True(t, f.srv.AllUpstreamsDiscovered())
}

func TestErrorWithoutJSONHasAReason(t *testing.T) {
	t.Parallel()

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"m"}]}`)

			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(up.Close)

	f := newManagedFixture(t, config.UpstreamConfig{URL: up.URL})
	require.NoError(t, f.srv.RefreshModels(t.Context()))
	rec := f.request(t, http.MethodPost, "/v1/messages", `{"model":"cloud/m"}`, nil)
	require.Equal(t, http.StatusNotFound, rec.Code)
	f.store.Flush()
	require.Equal(t, "request_error", f.store.Recent()[0].Reason)
}
