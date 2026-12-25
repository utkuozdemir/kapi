package proxy_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
)

func setupClientProxy(t *testing.T, change func(*config.Config), upstream http.HandlerFunc) (
	http.Handler, *policy.Engine, *activity.Store,
) {
	t.Helper()

	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"org/m1","owned_by":"x"},{"id":"hidden"}]}`))

			return
		}
		upstream(w, r)
	}))
	t.Cleanup(upSrv.Close)

	contextWindow := 4096
	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: upSrv.URL})
	cfg.Users = map[string]config.UserConfig{"bob": {Name: "Bob", Role: config.RoleMember}}
	cfg.Clients = map[string]config.ClientConfig{"bob_cli": {User: "bob", Key: "sk-bob"}}
	cfg.Models = map[string]config.ModelConfig{"mac/org/m1": {ContextWindow: &contextWindow}}
	if change != nil {
		change(&cfg)
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	store := activity.NewStore(100, time.Now)
	t.Cleanup(func() { _ = store.Close() })
	srv, err := proxy.New(cfg, eng, nil, store, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.NoError(t, srv.RefreshModels(t.Context()))
	require.NoError(t, eng.SetModelMemberEnabled("mac/org/m1", true))

	return srv.Handler(), eng, store
}

func send(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "bearer sk-bob")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	req.Header.Set("Anthropic-Beta", "some-beta")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

func TestErrorFormatFollowsThePath(t *testing.T) {
	h, eng, _ := setupClientProxy(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte(`{"from":"upstream"}`))
	})

	checkAnthropic := func(rec *httptest.ResponseRecorder, status int, errType, code string) {
		t.Helper()
		require.Equal(t, status, rec.Code)
		var got struct {
			Type  string `json:"type"`
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
				Details struct {
					ErrorCode string `json:"error_code"`
				} `json:"details"`
			} `json:"error"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Equal(t, "error", got.Type)
		require.Equal(t, errType, got.Error.Type)
		require.Equal(t, code, got.Error.Details.ErrorCode)
		require.NotEmpty(t, got.Error.Message)
	}

	for _, path := range []string{
		"/v1/messages?beta=true", "/openai/messages", "/openai/v1/messages", "/v1/messages/count_tokens?beta=true",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, nil))
		checkAnthropic(rec, http.StatusUnauthorized, "authentication_error", "invalid_api_key")
		checkAnthropic(send(t, h, http.MethodPost, path, `{`), http.StatusBadRequest,
			"invalid_request_error", "invalid_request")
		checkAnthropic(send(t, h, http.MethodPost, path, `{"model":"hidden"}`), http.StatusNotFound,
			"not_found_error", "model_not_found")
	}
	checkAnthropic(send(t, h, http.MethodPost, "/v1/messages/batches", ""), http.StatusNotFound,
		"not_found_error", "not_found")

	rec := send(t, h, http.MethodPost, "/v1/chat/completions", `{"model":"hidden"}`)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Contains(t, rec.Body.String(), `"code":"model_not_found"`)
	require.NotContains(t, rec.Body.String(), `"details"`)

	rec = send(t, h, http.MethodPost, "/v1/messages", `{"model":"org/m1"}`)
	require.Equal(t, http.StatusTeapot, rec.Code)
	require.JSONEq(t, `{"from":"upstream"}`, rec.Body.String())

	require.NoError(t, eng.SetMaintenance(true, ""))
	rec = send(t, h, http.MethodPost, "/v1/messages", `{"model":"org/m1"}`)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), `"type":"api_error"`)
	require.Equal(t, "false", rec.Header().Get("X-Should-Retry"))
}

func TestUpstreamErrorPassesThroughUnchanged(t *testing.T) {
	const body = "{ \"type\": \"error\",\n \"error\": {\"type\": \"not_found_error\"} }"
	h, _, _ := setupClientProxy(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(body))
	})

	for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
		rec := send(t, h, http.MethodPost, path, `{"model":"org/m1"}`)
		require.Equal(t, http.StatusNotFound, rec.Code)
		require.Equal(t, body, rec.Body.String()) //nolint:testifylint // byte for byte
		require.Equal(t, "7", rec.Header().Get("Retry-After"))
	}
}

func TestUpstreamHeaderTimeoutReturns504(t *testing.T) {
	h, _, store := setupClientProxy(t, func(cfg *config.Config) {
		up := cfg.Upstreams["mac"]
		up.HeaderTimeout = 50 * time.Millisecond
		proxy.SetUpstream(cfg, up)
	}, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // the server notices a disconnect only after the body is read
		<-r.Context().Done()
	})

	rec := send(t, h, http.MethodPost, "/v1/messages", `{"model":"org/m1"}`)
	require.Equal(t, http.StatusGatewayTimeout, rec.Code)
	require.Contains(t, rec.Body.String(), `"type":"timeout_error"`)
	require.Contains(t, rec.Body.String(), `"error_code":"upstream_timeout"`)

	rec = send(t, h, http.MethodPost, "/v1/chat/completions", `{"model":"org/m1"}`)
	require.Equal(t, http.StatusGatewayTimeout, rec.Code)
	require.Contains(t, rec.Body.String(), `"type":"server_error"`)
	require.Equal(t, 2, store.Query(activity.Query{Reason: "upstream_timeout", Limit: 10}).Matched)
}

func TestCountTokens(t *testing.T) {
	h, eng, store := setupClientProxy(t, func(cfg *config.Config) {
		cfg.Pools = map[string]config.PoolConfig{"mac": {MaxConcurrentRequests: 1}}
	}, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/v1/messages/count_tokens?beta=true" ||
			r.Header.Get("Anthropic-Beta") != "some-beta" {
			w.WriteHeader(http.StatusTeapot)

			return
		}
		_, _ = w.Write([]byte(`{"input_tokens":42}`))
	})
	count := func() *httptest.ResponseRecorder {
		return send(t, h, http.MethodPost, "/v1/messages/count_tokens?beta=true", `{"model":"org/m1"}`)
	}
	setState := func(state policy.ModelLoadState) {
		eng.RecordUpstreamRuntime("mac", policy.UpstreamRuntime{
			Models: map[string]policy.ModelRuntime{"org/m1": {State: state}},
		})
	}

	// The only slot is taken.
	dec, lease := eng.Admit("bob", "bob_cli", "mac/org/m1", nil)
	require.True(t, dec.Allowed)
	defer lease.Release()

	for _, state := range []policy.ModelLoadState{"", policy.ModelStateLoaded} {
		setState(state)
		rec := count()
		require.Equal(t, http.StatusOK, rec.Code)
		require.JSONEq(t, `{"input_tokens":42}`, rec.Body.String())
	}

	setState(policy.ModelStateUnloaded)
	rec := count()
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Contains(t, rec.Body.String(), `"type":"overloaded_error"`)
	require.Equal(t, "false", rec.Header().Get("X-Should-Retry"))
	require.Empty(t, rec.Header().Get("Retry-After"))

	// Ollama only reports the loaded models.
	eng.RecordUpstreamRuntime("mac", policy.UpstreamRuntime{DefaultUnloaded: true})
	require.Equal(t, http.StatusServiceUnavailable, count().Code)

	require.Zero(t, store.Query(activity.Query{Limit: 10}).Matched)
	require.Len(t, eng.Snapshot().ActiveRequestList, 1)
}

func TestGetModel(t *testing.T) {
	h, _, _ := setupClientProxy(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	const item = `{"object":"model","id":"org/m1","created":0,"owned_by":"x","context_length":4096}`

	rec := send(t, h, http.MethodGet, "/v1/models?limit=1000", "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"object":"list","data":[`+item+`]}`, rec.Body.String())

	for _, path := range []string{"/v1/models/org/m1", "/v1/models/org%2Fm1", "/openai/v1/models/org/m1"} {
		rec = send(t, h, http.MethodGet, path, "")
		require.Equal(t, http.StatusOK, rec.Code, path)
		require.JSONEq(t, item, rec.Body.String())
	}
	for _, id := range []string{"hidden", "none"} {
		rec = send(t, h, http.MethodGet, "/v1/models/"+id, "")
		require.Equal(t, http.StatusNotFound, rec.Code)
		require.Contains(t, rec.Body.String(), "model_not_found")
	}
	rec = send(t, h, http.MethodGet, "/v1/models/", "")
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Contains(t, rec.Body.String(), "route not allowed")
}
