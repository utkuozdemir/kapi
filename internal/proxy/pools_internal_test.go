package proxy

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

// testUpstream is a server which can go down and which remembers the requests.
type testUpstream struct {
	*httptest.Server

	mu     sync.Mutex
	models string
	down   bool
	lists  int
	bodies []string
}

func newTestUpstream(t *testing.T, models string) *testUpstream {
	t.Helper()

	up := &testUpstream{models: models}
	up.Server = httptest.NewServer(up)
	t.Cleanup(up.Close)

	return up
}

func (u *testUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	defer u.mu.Unlock()

	if r.URL.Path == "/v1/models" {
		u.lists++
	}
	if u.down {
		w.WriteHeader(http.StatusInternalServerError)

		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/v1/models" {
		_, _ = io.WriteString(w, `{"object":"list","data":[`+u.models+`]}`)

		return
	}
	u.bodies = append(u.bodies, string(body))
	_, _ = io.WriteString(w, `{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
}

func (u *testUpstream) set(models string, down bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.models, u.down = models, down
}

func (u *testUpstream) seen() (int, []string) {
	u.mu.Lock()
	defer u.mu.Unlock()

	return u.lists, append([]string{}, u.bodies...)
}

func setupTwoPools(t *testing.T, a, b *testUpstream) (*Server, *policy.Engine, *activity.Store) {
	t.Helper()

	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"box_a": {URL: a.URL}, "box_b": {URL: b.URL}}
	cfg.DefaultUpstreams = []string{"box_a", "box_b"}
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{"bob_cli": {User: "bob", Key: "sk-bob"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	store := activity.NewStore(100, time.Now)
	t.Cleanup(func() { _ = store.Close() })
	srv, err := New(cfg, eng, nil, store, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	return srv, eng, store
}

func requestAsBob(t *testing.T, srv *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer sk-bob")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	return rec
}

func chatAsBob(t *testing.T, srv *Server, model string) *httptest.ResponseRecorder {
	t.Helper()

	return requestAsBob(t, srv, http.MethodPost, "/v1/chat/completions", `{"model":"`+model+`"}`)
}

func TestSameModelOnTwoUpstreams(t *testing.T) {
	a, b := newTestUpstream(t, `{"id":"dup"},{"id":"org/only-a"}`), newTestUpstream(t, `{"id":"dup"}`)
	srv, eng, store := setupTwoPools(t, a, b)
	require.NoError(t, srv.RefreshModels(t.Context()))

	rec := requestAsBob(t, srv, http.MethodGet, "/v1/models", "")
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	names := make([]string, 0, len(list.Data))
	for _, m := range list.Data {
		names = append(names, m.ID)
	}
	require.Equal(t, []string{"dup", "org/only-a", "box_b/dup"}, names)

	for _, model := range []string{"dup", "box_a/dup", "org/only-a", "box_a/org/only-a", "box_b/dup"} {
		require.Equal(t, http.StatusOK, chatAsBob(t, srv, model).Code, model)
	}
	_, bodies := a.seen()
	require.Equal(t, []string{
		`{"model":"dup"}`, `{"model":"dup"}`, `{"model":"org/only-a"}`, `{"model":"org/only-a"}`,
	}, bodies)
	_, bodies = b.seen()
	require.Equal(t, []string{`{"model":"dup"}`}, bodies)

	store.Flush()
	last := store.Recent()[0]
	require.Equal(t, "box_b/dup", last.Model)
	require.Equal(t, "box_b", last.Upstream)

	// Neither a busy pool nor an upstream which is off sends the request to the other one.
	require.NoError(t, eng.SetAccessLevel("box_a", "alice", policy.AccessLevelExclusive, 0))
	require.Equal(t, http.StatusServiceUnavailable, chatAsBob(t, srv, "dup").Code)
	require.Equal(t, http.StatusOK, chatAsBob(t, srv, "box_b/dup").Code)
	require.NoError(t, eng.SetAccessLevel("box_a", "alice", policy.AccessLevelNormal, 0))

	a.set("", true)
	require.Error(t, srv.RefreshModels(t.Context()))
	require.Equal(t, http.StatusInternalServerError, chatAsBob(t, srv, "dup").Code)
	_, bodies = b.seen()
	require.Len(t, bodies, 2)
}

func TestNewModelWorksAtOnce(t *testing.T) {
	a, b := newTestUpstream(t, `{"id":"old"}`), newTestUpstream(t, "")
	srv, _, _ := setupTwoPools(t, a, b)
	require.NoError(t, srv.RefreshModels(t.Context()))

	a.set(`{"id":"old"},{"id":"new"}`, false)
	require.Equal(t, http.StatusOK, chatAsBob(t, srv, "new").Code)
	lists, _ := a.seen()
	require.Equal(t, 2, lists)

	// The next unknown names do not ask the upstreams again within the interval.
	for range 3 {
		rec := chatAsBob(t, srv, "typo")
		require.Equal(t, http.StatusNotFound, rec.Code)
		require.Contains(t, rec.Body.String(), "model_not_found")
	}
	lists, _ = a.seen()
	require.Equal(t, 2, lists)

	srv.askedAgainAt = time.Now().Add(-askAgainInterval)
	require.Equal(t, http.StatusNotFound, chatAsBob(t, srv, "typo").Code)
	lists, _ = a.seen()
	require.Equal(t, 3, lists)
}

func TestUpstreamWhichHasNotAnsweredYet(t *testing.T) {
	a, b := newTestUpstream(t, `{"id":"m"}`), newTestUpstream(t, `{"id":"m"}`)
	b.set("", true)
	srv, _, _ := setupTwoPools(t, a, b)

	// Its models are unknown, so this is not a 404.
	require.Equal(t, http.StatusBadGateway, chatAsBob(t, srv, "box_b/m").Code)
	require.Equal(t, http.StatusOK, chatAsBob(t, srv, "m").Code)
	require.False(t, srv.AllUpstreamsDiscovered())

	b.set(`{"id":"m"}`, false)
	require.NoError(t, srv.RefreshModels(t.Context()))
	require.True(t, srv.AllUpstreamsDiscovered())
	require.Equal(t, http.StatusOK, chatAsBob(t, srv, "box_b/m").Code)

	// Afterwards the last known models stay, and an unknown name is a 404.
	b.set("", true)
	require.Error(t, srv.RefreshModels(t.Context()))
	require.Contains(t, requestAsBob(t, srv, http.MethodGet, "/v1/models", "").Body.String(), "box_b/m")
	require.Equal(t, http.StatusNotFound, chatAsBob(t, srv, "box_b/typo").Code)
}

func TestUnknownNameDoesNotWaitForUpstreamWhichIsOff(t *testing.T) {
	a, b := newTestUpstream(t, `{"id":"m"}`), newTestUpstream(t, `{"id":"m"}`)
	srv, _, _ := setupTwoPools(t, a, b)
	b.set("", true)
	require.Error(t, srv.RefreshModels(t.Context()))
	before, _ := b.seen()

	require.Equal(t, http.StatusNotFound, chatAsBob(t, srv, "box_a/typo").Code)
	after, _ := b.seen()
	require.Equal(t, before, after)
}

func TestShortNameBeforeDefaultUpstreamAnswers(t *testing.T) {
	a, b := newTestUpstream(t, `{"id":"m"}`), newTestUpstream(t, `{"id":"other"}`)
	a.set("", true)
	srv, _, _ := setupTwoPools(t, a, b)

	require.Equal(t, http.StatusBadGateway, chatAsBob(t, srv, "m").Code)
	require.Equal(t, http.StatusBadGateway, requestAsBob(t, srv, http.MethodGet, "/v1/models/m", "").Code)

	a.set(`{"id":"m"}`, false)
	require.NoError(t, srv.RefreshModels(t.Context()))
	require.Equal(t, http.StatusOK, chatAsBob(t, srv, "m").Code)
	require.Equal(t, http.StatusNotFound, chatAsBob(t, srv, "typo").Code)
}
