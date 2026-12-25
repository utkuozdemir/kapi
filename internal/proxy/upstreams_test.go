package proxy_test

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
)

type managedFixture struct {
	eng     *policy.Engine
	store   *activity.Store
	srv     *proxy.Server
	handler http.Handler
}

// newManagedFixture starts with the passed upstream, for what an admin cannot add, or with none.
func newManagedFixture(t *testing.T, inConfig ...config.UpstreamConfig) *managedFixture {
	t.Helper()

	cfg := config.Default()
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "kapi-key"}}
	for _, uc := range inConfig {
		uc.DefaultMemberAccess = config.MemberAccessAllow
		cfg.Upstreams = map[string]config.UpstreamConfig{"cloud": uc}
	}
	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	store := activity.NewStore(100, time.Now)
	t.Cleanup(func() { _ = store.Close() })
	srv, err := proxy.New(cfg, eng, nil, store, nil)
	require.NoError(t, err)
	eng.OnConfigChange(func(_, after config.Config) {
		require.NoError(t, srv.SetUpstreams(after.ResolvedUpstreams()))
	})

	return &managedFixture{eng: eng, store: store, srv: srv, handler: srv.Handler()}
}

func (f *managedFixture) add(t *testing.T, uc config.UpstreamConfig) string {
	t.Helper()

	uc.Name = "cloud"
	id, err := f.eng.AddUpstream(policy.NewUpstream{UpstreamConfig: uc})
	require.NoError(t, err)

	return id
}

func (f *managedFixture) request(
	t *testing.T,
	method, path, body string,
	header http.Header,
) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	maps.Copy(req.Header, header)
	req.Header.Set("Authorization", "Bearer kapi-key")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)

	return rec
}

func TestUpstreamsChangeWhileKapiRuns(t *testing.T) {
	t.Parallel()

	var asked atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/models") {
			asked.Add(1)
			_, _ = io.WriteString(w, `{"data":[{"id":"org/one"},{"id":"org/two"},{"id":"other"}]}`)

			return
		}
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{"path": r.URL.Path}))
	}))
	t.Cleanup(up.Close)

	f := newManagedFixture(t)
	require.JSONEq(t, `{"object":"list","data":[]}`, f.request(t, http.MethodGet, "/v1/models", "", nil).Body.String())
	require.True(t, f.srv.AllUpstreamsDiscovered())
	f.srv.StartRuntimePolling(t.Context())

	id := f.add(t, config.UpstreamConfig{URL: up.URL + "/api/v2", Models: []string{"ORG/*"}})
	models := func() []string { return f.eng.Snapshot().DiscoveredModels }
	require.Eventually(t, func() bool { return len(models()) == 2 }, 5*time.Second, time.Millisecond)
	require.Equal(t, []string{"cloud/org/one", "cloud/org/two"}, models())

	// A URL with a path is used as it is.
	rec := f.request(t, http.MethodPost, "/v1/chat/completions", `{"model":"cloud/org/one"}`, nil)
	require.JSONEq(t, `{"path":"/api/v2/chat/completions"}`, rec.Body.String())
	rec = f.request(t, http.MethodPost, "/v1/chat/completions", `{"model":"cloud/other"}`, nil)
	require.Equal(t, http.StatusNotFound, rec.Code)

	// Other settings of the engine do not make kapi ask again.
	before := asked.Load()
	require.NoError(t, f.eng.SetBudget("day", config.BudgetConfig{Window: time.Hour, MaxActiveTime: time.Minute}))
	require.NoError(t, f.eng.UpdateUpstream(id, policy.UpstreamEdit{Models: &[]string{}}))
	require.Eventually(t, func() bool { return len(models()) == 3 }, 5*time.Second, time.Millisecond)
	require.Equal(t, before+1, asked.Load())

	require.NoError(t, f.eng.DeleteUpstream(id))
	require.Empty(t, models())
	rec = f.request(t, http.MethodPost, "/v1/chat/completions", `{"model":"cloud/org/one"}`, nil)
	require.Equal(t, http.StatusNotFound, rec.Code)
}

func TestOnlyKnownHeadersPass(t *testing.T) {
	t.Parallel()

	got := make(chan http.Header, 1)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"claude","max_input_tokens":200000,"max_tokens":64000,`+
				`"capabilities":{"image_input":{"supported":true},"thinking":{"supported":true}}}]}`)

			return
		}
		got <- r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Anthropic-Organization-Id", "org-secret")
		w.Header().Set("Set-Cookie", "a=b")
		w.Header().Set("Request-Id", "req-1")
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(up.Close)

	f := newManagedFixture(t, config.UpstreamConfig{Type: "anthropic", URL: up.URL, APIKey: "provider-key"})
	require.NoError(t, f.srv.RefreshModels(t.Context()))

	rec := f.request(t, http.MethodPost, "/v1/messages", `{"model":"cloud/claude"}`, http.Header{
		"X-Forwarded-For": {"10.0.0.7"}, "Tailscale-User-Login": {"alice@example.com"}, "Cookie": {"c=d"},
		"Anthropic-Beta": {"tools"},
	})
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "req-1", rec.Header().Get("Request-Id"))
	require.Empty(t, rec.Header().Get("Anthropic-Organization-Id"))
	require.Empty(t, rec.Header().Get("Set-Cookie"))

	h := <-got
	require.Equal(t, "provider-key", h.Get("X-Api-Key"))
	require.Empty(t, h.Get("Authorization"))
	require.Equal(t, "2023-06-01", h.Get("Anthropic-Version"))
	require.Equal(t, "tools", h.Get("Anthropic-Beta"))
	for _, name := range []string{"X-Forwarded-For", "Tailscale-User-Login", "Cookie"} {
		require.Empty(t, h.Get(name), name)
	}

	var item struct {
		ContextLength int `json:"context_length"`
		TopProvider   struct {
			MaxCompletionTokens int `json:"max_completion_tokens"`
		} `json:"top_provider"`
	}
	rec = f.request(t, http.MethodGet, "/v1/models/cloud/claude", "", nil)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &item))
	require.Equal(t, 200000, item.ContextLength)
	require.Equal(t, 64000, item.TopProvider.MaxCompletionTokens)
}

func TestProblemsWithTheAccountHaveAnOwnText(t *testing.T) {
	t.Parallel()

	const leak = "sk-part-of-the-key"
	for name, tc := range map[string]struct {
		status, want int
		body, code   string
		retryAfter   string // sent and expected
		noRetry      bool
	}{
		"wrong key":       {status: 401, want: 502, body: leak, code: "upstream_account_error"},
		"no credit":       {status: 402, want: 502, body: leak, code: "upstream_account_error"},
		"credit in use":   {status: 402, want: 429, body: leak, code: "upstream_rate_limit", retryAfter: "7"},
		"refused":         {status: 403, want: 502, body: leak, code: "upstream_refused"},
		"rate limit":      {status: 429, want: 429, body: leak, code: "upstream_rate_limit", retryAfter: "7"},
		"above the limit": {status: 429, want: 429, body: leak, code: "upstream_rate_limit", noRetry: true},
		"google key":      {status: 400, want: 502, body: "API key not valid: " + leak, code: "upstream_account_error"},
		"wait, no retry": {
			status: 429, want: 429, body: leak, code: "upstream_rate_limit", retryAfter: "7", noRetry: true,
		},
		"openai credit":   {status: 429, want: 502, body: `{"error":{"code":"insufficient_quota"}}`, code: "upstream_account_error"},
		"openai limit":    {status: 429, want: 502, body: `{"error":{"code":"billing_hard_limit_reached"}}`, code: "upstream_account_error"},
		"redirect":        {status: 307, want: 502, body: leak, code: "upstream_account_error"},
		"invalid request": {status: 400, want: 400, body: `{"error":"temperature is too high"}`},
		"repeated word":   {status: 400, want: 400, body: `{"error":"unknown tool get_billing_info, api key"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet {
					_, _ = io.WriteString(w, `{"data":[{"id":"m"}]}`)

					return
				}
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				if tc.noRetry {
					w.Header().Set("X-Should-Retry", "false")
				}
				w.Header().Set("Location", "http://127.0.0.1:1/")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(up.Close)

			f := newManagedFixture(t, config.UpstreamConfig{Type: "openai", URL: up.URL, APIKey: "k"})
			require.NoError(t, f.srv.RefreshModels(t.Context()))
			rec := f.request(t, http.MethodPost, "/v1/chat/completions", `{"model":"cloud/m"}`, nil)
			require.Equal(t, tc.want, rec.Code)
			if tc.code == "" {
				require.Equal(t, tc.body, rec.Body.String())

				return
			}
			require.Contains(t, rec.Body.String(), `"code":"`+tc.code+`"`)
			require.NotContains(t, rec.Body.String(), leak)
			require.Equal(t, tc.retryAfter, rec.Header().Get("Retry-After"))
			require.Equal(t, tc.retryAfter == "" || tc.noRetry, rec.Header().Get("X-Should-Retry") == "false")

			f.store.Flush()
			events := f.store.Recent()
			require.Len(t, events, 1)
			require.Equal(t, tc.code, events[0].Reason)
			require.NotEmpty(t, events[0].ReasonDetail)
		})
	}
}

func TestCheckUpstream(t *testing.T) {
	t.Parallel()

	serve := func(h http.HandlerFunc) string {
		up := httptest.NewServer(h)
		t.Cleanup(up.Close)

		return up.URL
	}
	models := func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good" {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}
		switch r.URL.Path {
		case "/v1/models":
			_, _ = io.WriteString(w, `{"data":[{"id":"models/b"},{"id":"models/a"}]}`)
		case "/api/ps":
			_, _ = io.WriteString(w, `{"models":[]}`)
		default:
			http.NotFound(w, r)
		}
	}
	url := serve(models)

	for name, tc := range map[string]struct {
		uc   config.UpstreamConfig
		want proxy.UpstreamCheck
	}{
		"ollama": {
			config.UpstreamConfig{Type: "generic", URL: url, APIKey: "good"},
			proxy.UpstreamCheck{Type: "ollama", Models: []string{"models/a", "models/b"}},
		},
		"google": {
			config.UpstreamConfig{Type: "google", URL: url, APIKey: "good"},
			proxy.UpstreamCheck{Type: "google", Models: []string{"a", "b"}},
		},
		"wrong key": {
			config.UpstreamConfig{Type: "generic", URL: url, APIKey: "bad"},
			proxy.UpstreamCheck{Problem: "The upstream does not accept the API key."},
		},
		"no key": {
			config.UpstreamConfig{Type: "generic", URL: url},
			proxy.UpstreamCheck{Problem: "The upstream needs an API key."},
		},
		// The model list of OpenRouter is public, so kapi must use the one for the API key.
		"openrouter with a wrong key": {
			config.UpstreamConfig{Type: "openrouter", APIKey: "bad", URL: serve(
				func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v1/models/user" {
						w.WriteHeader(http.StatusUnauthorized)
					} else {
						_, _ = io.WriteString(w, `{"data":[]}`)
					}
				})},
			proxy.UpstreamCheck{Problem: "The upstream does not accept the API key."},
		},
		"no list of models": {
			config.UpstreamConfig{Type: "generic", URL: serve(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `<html>`)
			})},
			proxy.UpstreamCheck{Problem: "The answer is not a list of models. Check the address."},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, proxy.CheckUpstream(t.Context(), tc.uc))
		})
	}

	off := proxy.CheckUpstream(t.Context(), config.UpstreamConfig{Type: "generic", URL: "http://127.0.0.1:1"})
	require.Contains(t, off.Problem, "kapi cannot connect to 127.0.0.1:1")

	noList := proxy.CheckUpstream(t.Context(), config.UpstreamConfig{
		Type: "generic", URL: strings.Replace(url, "http://", "http://me:hunter2@", 1) + "/api", APIKey: "good",
	})
	require.Contains(t, noList.Problem, "has no list of models at "+url+"/api/models")
	require.NotContains(t, noList.Problem, "hunter2")
}
