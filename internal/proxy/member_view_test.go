package proxy_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	portalapi "github.com/utkuozdemir/kapi/api/portal"
	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
)

// memberView is a kapi in which everything that the member Bob must not see has "hidden" in its name.
type memberView struct {
	eng     *policy.Engine
	act     *activity.Store
	reg     *prometheus.Registry
	trusted http.Handler
	proxy   http.Handler
	lists   *atomic.Int64 // requests for a model list
}

func newMemberView(t *testing.T) *memberView {
	t.Helper()

	var lists atomic.Int64
	upstream := func(models ...string) config.UpstreamConfig {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path != "/v1/models" {
				_, _ = io.WriteString(w, `{"usage":{"prompt_tokens":1,"completion_tokens":1}}`)

				return
			}
			lists.Add(1)
			var items []string
			for _, m := range models {
				items = append(items, fmt.Sprintf(`{"id":%q}`, m))
			}
			_, _ = io.WriteString(w, `{"data":[`+strings.Join(items, ",")+`]}`)
		}))
		t.Cleanup(ts.Close)

		return config.UpstreamConfig{URL: ts.URL}
	}

	cfg := config.Default()
	sharedPool := upstream("hidden-3")
	sharedPool.Pool = "home"
	cfg.Upstreams = map[string]config.UpstreamConfig{
		"home":          upstream("open", "hidden-1"),
		"hidden_shared": sharedPool,
		"hidden_cloud":  upstream("hidden-2"),
		"hidden_down":   {URL: "http://127.0.0.1:1"},
	}
	cfg.DefaultUpstreams = []string{"home", "hidden_shared", "hidden_cloud", "hidden_down"}
	cfg.TrustedProxyListen = "127.0.0.1:0"
	cfg.TrustedHeader = "X-User"
	cfg.Policy.MaxUserAPIKeys = 3
	cfg.Users = map[string]config.UserConfig{
		"hidden_admin": {Name: "Hidden Admin", Role: config.RoleAdmin, Identity: "admin@example.com"},
		"bob":          {Name: "Bob", Role: config.RoleMember, Identity: "bob@example.com"},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"hidden_admin_cli": {User: "hidden_admin", Key: "sk-admin"},
		"bob_cli":          {User: "bob", Key: "sk-bob"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	act := activity.NewStore(100, time.Now)
	t.Cleanup(func() { _ = act.Close() })
	reg := prometheus.NewRegistry()
	logger := slog.New(slog.DiscardHandler)
	ps, err := proxy.New(cfg, eng, metrics.New(eng, reg), act, logger)
	require.NoError(t, err)
	as, err := admin.New(eng, reg, act, logger)
	require.NoError(t, err)
	as.SetMeta(admin.Meta{Config: &cfg})
	ps.SetPortalHandler(func(w http.ResponseWriter, r *http.Request, id proxy.TrustedIdentity) {
		as.ServePortal(w, r, admin.PortalCaller{
			UserID: id.UserID, UserName: id.UserName, ClientID: id.ClientID, Role: id.Role,
		})
	})

	_ = ps.RefreshModels(t.Context()) // hidden_down does not answer
	used, size := int64(60<<30), int64(20<<30)
	eng.RecordUpstreamRuntime("home", policy.UpstreamRuntime{
		MemoryUsedBytes: &used,
		Models: map[string]policy.ModelRuntime{
			"open":     {State: policy.ModelStateLoaded, MemoryBytes: &size},
			"hidden-1": {State: policy.ModelStateLoaded, MemoryBytes: &size},
		},
	})
	require.NoError(t, eng.SetUserModelAccessBatch([]policy.UserModelAccessRule{
		{User: "bob", Model: "home/open", Access: policy.ModelAccessAllow},
	}))

	return &memberView{
		eng: eng, act: act, reg: reg, trusted: ps.TrustedHeaderHandler(), proxy: ps.Handler(), lists: &lists,
	}
}

func (v *memberView) bob(
	t *testing.T, h http.Handler, method, path, contentType string, body []byte,
) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(body))
	req.Header.Set("X-User", "bob@example.com")
	req.Header.Set("Authorization", "Bearer sk-bob")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

// states are the situations in which a request of Bob can get another answer.
func (v *memberView) states(t *testing.T) map[string]func() {
	t.Helper()

	return map[string]func(){
		"normal": func() {},
		"exclusive": func() {
			for _, pool := range []string{"hidden_cloud", "home"} {
				require.NoError(t, v.eng.SetAccessLevel(pool, "hidden_admin", policy.AccessLevelExclusive, time.Hour))
			}
		},
		"paused":      func() { require.NoError(t, v.eng.SetUserPause("bob", time.Hour, "1h")) },
		"maintenance": func() { require.NoError(t, v.eng.SetMaintenance(true, "")) },
	}
}

func modelRequest(t *testing.T, isMultipart bool, model string) (string, []byte) {
	t.Helper()

	if !isMultipart {
		return "application/json", fmt.Appendf(nil, `{"model":%q}`, model)
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	require.NoError(t, w.WriteField("model", model))
	require.NoError(t, w.Close())

	return w.FormDataContentType(), buf.Bytes()
}

// A member cannot tell a model which they may not use from one which does not exist.
func TestMemberCannotTellHiddenFromUnknownModels(t *testing.T) {
	t.Parallel()

	for _, state := range []string{"normal", "exclusive", "paused", "maintenance"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()

			v := newMemberView(t)
			v.states(t)[state]()

			for _, name := range []string{
				"hidden-1", "home/hidden-1", "hidden-2", "hidden_cloud/hidden-2", "hidden_shared/hidden-3",
				"hidden_cloud/typo", "hidden_down/hidden-4",
			} {
				unknown := strings.ReplaceAll(name, "hidden", "absent")
				for _, h := range []http.Handler{v.proxy, v.trusted} {
					for endpoint, isMultipart := range proxy.InferenceEndpoints() {
						ct, body := modelRequest(t, isMultipart, name)
						hidden := v.bob(t, h, http.MethodPost, endpoint, ct, body)
						ct, body = modelRequest(t, isMultipart, unknown)
						absent := v.bob(t, h, http.MethodPost, endpoint, ct, body)
						requireSameAnswer(t, absent, hidden, endpoint+" "+name)
					}
					requireSameAnswer(t,
						v.bob(t, h, http.MethodGet, "/v1/models/"+unknown, "", nil),
						v.bob(t, h, http.MethodGet, "/v1/models/"+name, "", nil),
						"GET "+name,
					)
				}
			}
		})
	}
}

// The answer is also the same when an admin takes the access away while the request waits.
// A faster answer would show that the model exists.
func TestHiddenModelAsksTheUpstreamsLikeAnUnknownOne(t *testing.T) {
	t.Parallel()

	for _, model := range []string{"home/hidden-1", "home/unknown"} {
		v := newMemberView(t)
		before := v.lists.Load()
		rec := v.bob(t, v.proxy, http.MethodPost, "/v1/chat/completions", "application/json",
			[]byte(`{"model":"`+model+`"}`))
		require.Equal(t, http.StatusNotFound, rec.Code)
		require.Equal(t, before+3, v.lists.Load(), model)
	}
}

func TestLosingAccessInTheQueueLooksLikeAnUnknownModel(t *testing.T) {
	t.Parallel()

	v := newMemberView(t)
	require.NoError(t, v.eng.SetPoolCapacity("home", 1, nil))
	_, lease := v.eng.Admit("hidden_admin", "hidden_admin_cli", "home/hidden-1", nil)
	t.Cleanup(lease.Release)

	ct, body := modelRequest(t, false, "open")
	waiting := make(chan *httptest.ResponseRecorder, 1)
	go func() { waiting <- v.bob(t, v.proxy, http.MethodPost, "/v1/chat/completions", ct, body) }()
	require.Eventually(
		t,
		func() bool { return len(v.eng.Snapshot().QueuedRequests) == 1 },
		time.Second,
		time.Millisecond,
	)
	require.NoError(t, v.eng.SetUserModelAccessBatch([]policy.UserModelAccessRule{
		{User: "bob", Model: "home/open", Access: policy.ModelAccessDeny},
	}))
	refused := <-waiting

	ct, body = modelRequest(t, false, "absent")
	absent := v.bob(t, v.proxy, http.MethodPost, "/v1/chat/completions", ct, body)
	require.Equal(t, http.StatusNotFound, refused.Code)
	require.Equal(t, strings.ReplaceAll(absent.Body.String(), "absent", "open"), refused.Body.String())
	require.Equal(t, absent.Header(), refused.Header())

	v.act.Flush()
	for _, ev := range v.act.Query(activity.Query{Limit: 10}).Events {
		require.Empty(t, ev.Upstream)
		require.Contains(t, []string{"open", "absent"}, ev.Model)
	}
}

// An upstream which has not answered yet is visible only to users who could use its models.
func TestUnansweredUpstreamInTheModelList(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		access config.MemberAccess
		want   int
	}{
		"only admins": {config.MemberAccessDeny, http.StatusOK},
		"members":     {config.MemberAccessAllow, http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg := config.Default()
			cfg.Upstreams = map[string]config.UpstreamConfig{
				"down": {URL: "http://127.0.0.1:1", DefaultMemberAccess: tc.access, Models: []string{"a"}},
			}
			cfg.Users = map[string]config.UserConfig{"bob": {Name: "Bob", Role: config.RoleMember}}
			cfg.Clients = map[string]config.ClientConfig{"bob_cli": {User: "bob", Key: "sk-bob"}}
			eng, err := policy.New(cfg, "", time.Now)
			require.NoError(t, err)
			act := activity.NewStore(10, time.Now)
			t.Cleanup(func() { _ = act.Close() })
			ps, err := proxy.New(
				cfg, eng, metrics.New(eng, prometheus.NewRegistry()), act, slog.New(slog.DiscardHandler),
			)
			require.NoError(t, err)

			v := &memberView{}
			require.Equal(t, tc.want, v.bob(t, ps.Handler(), http.MethodGet, "/v1/models", "", nil).Code)
			require.Equal(t, tc.want == http.StatusBadGateway,
				v.bob(t, ps.Handler(), http.MethodGet, "/v1/models/down/a", "", nil).Code == http.StatusBadGateway)
			require.Equal(
				t,
				http.StatusNotFound,
				v.bob(
					t,
					ps.Handler(),
					http.MethodGet,
					"/v1/models/down/b",
					"",
					nil,
				).Code,
				"not offered by the upstream",
			)
		})
	}
}

func requireSameAnswer(t *testing.T, absent, hidden *httptest.ResponseRecorder, msg string) {
	t.Helper()

	require.Equal(t, http.StatusNotFound, hidden.Code, msg)
	require.Equal(t, absent.Code, hidden.Code, msg)
	require.Equal(t, strings.ReplaceAll(absent.Body.String(), "absent", "hidden"), hidden.Body.String(), msg)
	require.Equal(t, absent.Header(), hidden.Header(), msg)
}

// No address which a member can read names something that the member cannot use.
func TestMemberSeesOnlyWhatTheyCanUse(t *testing.T) {
	t.Parallel()

	doc, err := openapi3.NewLoader().LoadFromData(portalapi.Spec)
	require.NoError(t, err)

	for _, state := range []string{"normal", "exclusive", "paused", "maintenance"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()

			v := newMemberView(t)
			_, lease := v.eng.Admit("hidden_admin", "hidden_admin_cli", "hidden_cloud/hidden-2", nil)
			t.Cleanup(lease.Release)
			ct, body := modelRequest(t, false, "home/open")
			require.Equal(t, http.StatusOK, v.bob(t, v.proxy, http.MethodPost, "/v1/chat/completions", ct, body).Code)
			for _, denied := range []bool{true, false} {
				v.act.Record(activity.Record{
					At: time.Now(), Upstream: "hidden_cloud", UserID: "hidden_admin", UserName: "Hidden Admin",
					ClientID: "hidden_admin_cli", Model: "hidden_cloud/hidden-2", Kind: activity.KindChat,
					Status: http.StatusOK, Duration: time.Second, HasUsage: true, InputTokens: 1, Denied: denied,
				})
			}
			v.act.Flush()
			v.states(t)[state]()
			ct, body = modelRequest(t, false, "home/open")
			if state != "normal" { // the denial of a model which Bob can use must not name anything else either
				rec := v.bob(t, v.proxy, http.MethodPost, "/v1/chat/completions", ct, body)
				require.Equal(t, http.StatusServiceUnavailable, rec.Code)
				requireNothingHidden(t, rec, "denied request")
			}

			var paths []string
			for path, item := range doc.Paths.Map() {
				if item.Get != nil {
					paths = append(paths, "/api/v1"+strings.ReplaceAll(path, "{id}", "1"))
				}
			}
			require.Contains(t, paths, "/api/v1/me/status")
			for _, path := range append(paths, "/v1/models", "/v1/kapi/status", "/openai/v1/models", "/healthz") {
				rec := v.bob(t, v.trusted, http.MethodGet, path, "", nil)
				require.Equal(t, http.StatusOK, rec.Code, path+rec.Body.String())
				requireNothingHidden(t, rec, path)
			}
			for _, path := range []string{"/v1/models", "/v1/kapi/status"} {
				rec := v.bob(t, v.proxy, http.MethodGet, path, "", nil)
				require.Equal(t, http.StatusOK, rec.Code, path)
				requireNothingHidden(t, rec, path)
			}
		})
	}
}

func requireNothingHidden(t *testing.T, rec *httptest.ResponseRecorder, msg string) {
	t.Helper()

	require.NotContains(t, strings.ToLower(rec.Body.String()), "hidden", msg)
	for name, values := range rec.Header() {
		require.NotContains(t, strings.ToLower(name+strings.Join(values, " ")), "hidden", msg)
	}
}

// The activity has the refused requests, with the name which the client sent. Only admins see why.
func TestRefusedModelNamesAreRecorded(t *testing.T) {
	t.Parallel()

	v := newMemberView(t)
	details := map[string]string{
		"hidden-2":             `model is not enabled for this user: "hidden_cloud/hidden-2"`,
		"typo":                 `unknown model "typo", and upstream "hidden_down" has not answered yet`,
		"home/typo":            `unknown model "home/typo"`,
		"hidden_down/hidden-4": `unknown model "hidden-4", and upstream "hidden_down" has not answered yet`,
	}
	for name := range details {
		ct, body := modelRequest(t, false, name)
		require.Equal(t, http.StatusNotFound,
			v.bob(t, v.proxy, http.MethodPost, "/v1/chat/completions", ct, body).Code)
	}
	ct, body := modelRequest(t, false, "hidden-2")
	v.bob(t, v.proxy, http.MethodPost, "/v1/messages/count_tokens", ct, body)
	v.act.Flush()

	var page portalapi.ActivityPage
	rec := v.bob(t, v.trusted, http.MethodGet, "/api/v1/me/activity", "", nil)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
	require.Len(t, page.Events, len(details), "counting tokens is not recorded")
	for _, ev := range page.Events {
		require.Contains(t, details, ev.Model)
		require.True(t, ev.Denied)
		require.Equal(t, "model_not_found", *ev.Reason)
		require.Nil(t, ev.ReasonDetail)
		require.Empty(t, ev.Upstream)
	}

	for _, ev := range v.act.Query(activity.Query{Limit: 10}).Events {
		require.Equal(t, details[ev.Model], ev.ReasonDetail)
	}

	families, err := v.reg.Gather()
	require.NoError(t, err)
	for _, f := range families {
		if f.GetName() != "kapi_denied_requests_total" {
			continue
		}
		require.Len(t, f.GetMetric(), 1, "the names which clients send are not labels")
		require.InDelta(t, len(details), f.GetMetric()[0].GetCounter().GetValue(), 0)

		return
	}
	t.Fatal("kapi_denied_requests_total is missing")
}
