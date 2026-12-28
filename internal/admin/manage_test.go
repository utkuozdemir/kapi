package admin_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/api"
	portalapi "github.com/utkuozdemir/kapi/api/portal"
	"github.com/utkuozdemir/kapi/internal/config"
)

func decode[T any](t *testing.T, raw []byte) T {
	t.Helper()

	var out T
	require.NoError(t, json.Unmarshal(raw, &out), string(raw))

	return out
}

func TestAPIManagesUsersAndKeys(t *testing.T) {
	t.Parallel()

	f := newAPIFixture(t)
	created := decode[api.CreatedObject](t,
		f.do(t, http.MethodPost, "/api/v1/users", `{"name":"Carol D."}`, http.StatusCreated))
	require.Equal(t, "carol_d", created.Id)
	f.do(t, http.MethodPost, "/api/v1/users", `{"name":"Other","id":"carol_d"}`, http.StatusConflict)
	f.do(t, http.MethodPost, "/api/v1/users", `{"name":"Other","role":"owner"}`, http.StatusBadRequest)
	f.do(t, http.MethodPost, "/api/v1/users", `{"name":"Other","identity":"x"}`, http.StatusBadRequest)

	key := decode[api.ClientWithKey](t,
		f.do(t, http.MethodPost, "/api/v1/users/carol_d/clients", `{"name":"laptop"}`, http.StatusCreated))
	owner, ok := f.eng.AuthenticateRuntimeKey([]byte(key.Key))
	require.True(t, ok)
	require.Equal(t, "carol_d", owner.UserID)
	require.NotContains(t, f.logs.String(), key.Key)
	f.do(t, http.MethodPost, "/api/v1/users/alice/clients", `{"name":"laptop"}`, http.StatusCreated)
	f.do(t, http.MethodPost, "/api/v1/users/nobody/clients", `{"name":"laptop"}`, http.StatusNotFound)

	f.do(t, http.MethodPatch, "/api/v1/users/carol_d", `{"role":"admin"}`, http.StatusNoContent)
	f.do(t, http.MethodPatch, "/api/v1/users/carol_d", `{}`, http.StatusBadRequest)
	for _, u := range f.status(t).Users {
		require.Equal(t, u.Id == "carol_d", u.Managed != nil, u.Id)
		if u.Id == "carol_d" {
			require.Equal(t, api.UserRoleAdmin, u.Role)
			require.Equal(t, "Carol D.", u.Name)
		}
	}

	f.do(t, http.MethodDelete, "/api/v1/users/carol_d", "", http.StatusNoContent)
	_, ok = f.eng.AuthenticateRuntimeKey([]byte(key.Key))
	require.False(t, ok)
}

func TestAPIManagesUpstreams(t *testing.T) {
	t.Parallel()

	const secret = "provider-secret"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"b"},{"id":"a"}]}`)
	}))
	t.Cleanup(up.Close)

	f := newAPIFixture(t)
	const path = "/api/v1/upstreams"
	f.do(t, http.MethodPost, path, `{"name":"Cloud","type":"generic","url":"http://a"}`, http.StatusBadRequest)
	f.do(t, http.MethodPost, path, `{"name":"Cloud","type":"openai","url":"http://a","api_key":"x",`+
		`"default_member_access":"deny"}`, http.StatusBadRequest)
	created := decode[api.CreatedObject](t, f.do(t, http.MethodPost, path, `{"name":"Cloud","type":"generic","url":"`+
		up.URL+`","api_key":"`+secret+`","default_member_access":"deny","models":["a"]}`, http.StatusCreated))
	require.Equal(t, "cloud", created.Id)

	find := func() api.ConfigUpstream {
		raw := f.do(t, http.MethodGet, "/api/v1/config", "", http.StatusOK)
		require.NotContains(t, string(raw), secret)
		for _, u := range decode[api.ConfigSummary](t, raw).Upstreams {
			if u.Id == "cloud" {
				return u
			}
			require.False(t, u.Managed)
		}

		return api.ConfigUpstream{}
	}
	require.True(t, find().Managed)
	require.True(t, find().HasApiKey)
	require.Equal(t, []string{"a"}, find().Models)
	require.Equal(t, api.MemberAccessDeny, find().DefaultMemberAccess)
	require.NotContains(t, f.logs.String(), secret)
	require.Contains(t, f.logs.String(), "REDACTED")

	// The saved API key is used for a test, but it never goes to another address.
	test := func(body string) api.UpstreamTestResult {
		return decode[api.UpstreamTestResult](t, f.do(t, http.MethodPost, path+"/test", body, http.StatusOK))
	}
	require.Equal(t, []string{"a", "b"}, test(`{"type":"generic","upstream":"cloud","url":"`+up.URL+`"}`).Models)
	other := test(`{"type":"generic","upstream":"cloud","url":"` + up.URL + `/other"}`)
	require.NotNil(t, other.Problem)
	require.Contains(t, *other.Problem, "needs an API key")
	f.do(t, http.MethodPost, path+"/test", `{"type":"generic"}`, http.StatusBadRequest)

	f.do(t, http.MethodPatch, path+"/cloud", `{"url":"http://127.0.0.1:1"}`, http.StatusNoContent)
	require.False(t, find().HasApiKey)
	f.do(t, http.MethodPatch, path+"/mac", `{"name":"x"}`, http.StatusConflict)
	f.do(t, http.MethodDelete, path+"/mac", "", http.StatusConflict)
	f.do(t, http.MethodDelete, path+"/cloud", "", http.StatusNoContent)
	f.do(t, http.MethodDelete, path+"/cloud", "", http.StatusNotFound)
}

func TestAPIManagesLimitsAndModelDetails(t *testing.T) {
	t.Parallel()

	f := newAPIFixture(t)
	f.do(t, http.MethodPut, "/api/v1/budgets/5h",
		`{"window":"5h","max_active_time":"45m","enforce":true}`, http.StatusNoContent)
	f.do(t, http.MethodPut, "/api/v1/budgets/5h",
		`{"window":"0s","max_active_time":"45m","enforce":true}`, http.StatusBadRequest)
	f.do(t, http.MethodPut, "/api/v1/models/details",
		`{"model":"mac/org/m2","details":{"tags":["fast"],"memory_bytes":1024,"scores":{"overall":40}}}`,
		http.StatusNoContent)
	f.do(t, http.MethodPut, "/api/v1/models/details",
		`{"model":"mac/none","details":{"tags":["fast"]}}`, http.StatusNotFound)

	summary := decode[api.ConfigSummary](t, f.do(t, http.MethodGet, "/api/v1/config", "", http.StatusOK))
	budget := (*summary.Policy.Budgets)["5h"]
	require.True(t, budget.Managed)
	require.Equal(t, "45m0s", budget.MaxActiveTime)
	details := map[string]api.ConfigModel{}
	for _, m := range summary.Models {
		details[m.Id] = m
	}
	require.True(t, details["mac/org/m2"].Managed)
	require.Equal(t, 40, *details["mac/org/m2"].Details.Scores.Overall)

	f.do(t, http.MethodDelete, "/api/v1/budgets/5h", "", http.StatusNoContent)
	f.do(t, http.MethodDelete, "/api/v1/budgets/5h", "", http.StatusNotFound)
	f.do(t, http.MethodPut, "/api/v1/models/details", `{"model":"mac/org/m2","details":{}}`, http.StatusNoContent)
	require.NotContains(t, f.eng.Config().Models, "mac/org/m2")

	const pool = `{"name":"Studio","max_concurrent_requests":4,"queue_timeout":"0s","turn_duration":"1m","memory_bytes":0}`
	if _, inFile := f.eng.Config().Pools["mac"]; inFile {
		f.do(t, http.MethodPut, "/api/v1/pools/mac", pool, http.StatusConflict)
	} else {
		f.do(t, http.MethodPut, "/api/v1/pools/mac", pool, http.StatusNoContent)
		require.Equal(t, config.ByteSize(0), f.eng.Config().Pools["mac"].Memory)
		require.Equal(t, 4, f.eng.Config().Pools["mac"].MaxConcurrentRequests)
	}
	f.do(t, http.MethodPut, "/api/v1/pools/none", pool, http.StatusNotFound)
}

func FuzzManageAPI(f *testing.F) {
	for _, seed := range [][3]string{
		{http.MethodPost, "/users", `{"name":"Bob","role":"member"}`},
		{http.MethodPost, "/users/alice/clients", `{"name":"laptop"}`},
		{http.MethodPost, "/upstreams", `{"name":"a","type":"generic","url":"http://a","default_member_access":"deny"}`},
		{http.MethodPatch, "/upstreams/mac", `{"models":["*"]}`},
		{http.MethodPut, "/pools/mac", `{"name":"a","max_concurrent_requests":1,"queue_timeout":"1m","turn_duration":"1m","memory_bytes":1}`},
		{http.MethodPut, "/budgets/day", `{"window":"24h","max_active_time":"1h","enforce":false}`},
		{http.MethodPut, "/models/details", `{"model":"mac/m1","details":{"kind":"chat","scores":{}}}`},
		{http.MethodPost, "/announcements", `{"title":"a","text":"b","until":"2999-01-01T00:00:00Z"}`},
		{http.MethodPut, "/announcements/a", `{"title":"b"}`},
	} {
		f.Add(seed[0], seed[1], seed[2])
	}

	h := newAPIFixture(f).h

	f.Fuzz(func(t *testing.T, method, path, body string) {
		if path == "/upstreams/test" { // it connects to the address
			return
		}
		switch method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			method = http.MethodPost
		}
		req, err := http.NewRequestWithContext(
			t.Context(),
			method,
			"http://localhost/api/v1"+path,
			strings.NewReader(body),
		)
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.NotEqual(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	})
}

func TestAPIManagesAnnouncements(t *testing.T) {
	t.Parallel()

	f := newAPIFixture(t)
	const path = "/api/v1/announcements"
	require.Empty(t, f.status(t).Announcements)
	created := decode[api.CreatedObject](t, f.do(t, http.MethodPost, path,
		`{"title":"Maintenance","text":"**Saturday**","until":"2999-01-01T12:00:00Z"}`, http.StatusCreated))
	require.Equal(t, "maintenance", created.Id)
	f.do(t, http.MethodPost, path, `{"text":"x"}`, http.StatusBadRequest)
	f.do(t, http.MethodPost, path, `{"title":" "}`, http.StatusBadRequest)
	f.do(t, http.MethodPost, path, `{"title":"x","until":"2001-01-01T12:00:00Z"}`, http.StatusBadRequest)

	require.Len(t, f.status(t).Announcements, 1)
	require.Equal(t, "**Saturday**", f.status(t).Announcements[0].Text)
	portal := decode[portalapi.MemberStatus](t,
		f.do(t, http.MethodGet, "/api/v1/users/alice/portal/me/status", "", http.StatusOK))
	require.Len(t, portal.Announcements, 1)
	require.Equal(t, "Maintenance", portal.Announcements[0].Title)
	require.NotNil(t, portal.Announcements[0].Until)

	f.do(t, http.MethodPut, path+"/maintenance", `{"title":"Done"}`, http.StatusNoContent)
	require.Equal(t, "Done", f.status(t).Announcements[0].Title)
	require.Nil(t, f.status(t).Announcements[0].Until)
	f.do(t, http.MethodPut, path+"/none", `{"title":"Done"}`, http.StatusNotFound)
	f.do(t, http.MethodDelete, path+"/maintenance", "", http.StatusNoContent)
	f.do(t, http.MethodDelete, path+"/maintenance", "", http.StatusNotFound)
	require.Empty(t, f.status(t).Announcements)
}
