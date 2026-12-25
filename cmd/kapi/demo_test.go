package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/api"
)

// FuzzDemoControls clicks through the controls of a running demo in a random order. Every pair of bytes is one click:
// the first byte selects the control and the second one its target.
func FuzzDemoControls(f *testing.F) {
	admin := startDemo(f)

	all := make([]byte, 0, 2*demoControls)
	for i := range byte(demoControls) {
		all = append(all, i, i)
	}
	f.Add(all)
	f.Add([]byte{0, 0, 0, 0, 1, 0, 0, 0})

	f.Fuzz(func(t *testing.T, clicks []byte) {
		for i := 0; i+1 < min(len(clicks), 64); i += 2 {
			status := getDemoStatus(t, admin)
			method, path, body := demoClick(status, int(clicks[i]), int(clicks[i+1]))
			code, answer := callDemo(t, admin, method, path, body)
			require.Less(t, code, http.StatusInternalServerError, "%s %s %s: %s", method, path, body, answer)
		}
	})
}

const demoControls = 19

func demoClick(status api.Status, control, target int) (method, path, body string) {
	user := "/api/v1/users/" + status.Users[target%len(status.Users)].Id
	model := status.Models[target%len(status.Models)].Id
	poolID := status.Pools[target%len(status.Pools)].Id
	pool := "/api/v1/pools/" + poolID

	switch control % demoControls {
	case 0:
		if len(status.Requests) > 0 {
			id := status.Requests[target%len(status.Requests)].Id

			return http.MethodDelete, fmt.Sprintf("/api/v1/requests/%d", id), ""
		}
	case 1:
		if status.Queue != nil && len(*status.Queue) > 0 {
			id := (*status.Queue)[target%len(*status.Queue)].Id

			return http.MethodDelete, fmt.Sprintf("/api/v1/requests/%d", id), ""
		}
	case 2:
		return http.MethodDelete, "/api/v1/requests", ""
	case 3:
		return http.MethodPut, "/api/v1/maintenance", `{"reason":"update"}`
	case 4, 5:
		return http.MethodDelete, "/api/v1/maintenance", ""
	case 6:
		return http.MethodPut, user + "/pause", `{"duration":"1s"}`
	case 7:
		return http.MethodDelete, user + "/pause", ""
	case 8:
		level := []string{"low", "normal", "high", "top", "exclusive"}[target%5]

		return http.MethodPut, user + "/access-level", fmt.Sprintf(`{"level":%q,"pool":%q}`, level, poolID)
	case 9:
		return http.MethodPost, user + "/budgets/reset", ""
	case 10:
		return http.MethodPut, user + "/budgets/session", fmt.Sprintf(`{"enforced":%t}`, target%2 == 0)
	case 11:
		return http.MethodPatch, "/api/v1/models", fmt.Sprintf(`{"model":%q,"member_enabled":%t}`, model, target%2 == 0)
	case 12:
		return http.MethodPatch, "/api/v1/models", fmt.Sprintf(`{"all":true,"member_enabled":%t}`, target%2 == 0)
	case 13:
		return http.MethodDelete, "/api/v1/models?model=" + url.QueryEscape(model), ""
	case 14:
		return http.MethodPut, pool + "/capacity",
			fmt.Sprintf(`{"max_concurrent_requests":%d,"queue_timeout":"%ds"}`, target%9, target%3)
	case 15:
		return http.MethodDelete, pool + "/capacity", ""
	case 16:
		return http.MethodGet, user + "/portal/me/status", ""
	case 17:
		return http.MethodGet, "/api/v1/usage", ""
	}

	return http.MethodGet, "/metrics", ""
}

func startDemo(f *testing.F) (adminURL string) {
	f.Helper()

	addrs := make([]string, 2)
	for i := range addrs {
		l, err := new(net.ListenConfig).Listen(f.Context(), "tcp", "127.0.0.1:0")
		require.NoError(f, err)
		addrs[i] = l.Addr().String()
		require.NoError(f, l.Close())
	}

	args := os.Args
	os.Args = []string{"kapi", "--demo", "--proxy-listen", addrs[0], "--admin-listen", addrs[1]}
	go func() { _ = run() }() // ends with the test process

	adminURL = "http://" + addrs[1]
	require.Eventually(f, func() bool {
		req, _ := http.NewRequestWithContext(f.Context(), http.MethodGet, adminURL+"/healthz", nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}

		return res.Body.Close() == nil && res.StatusCode == http.StatusOK
	}, 30*time.Second, 50*time.Millisecond)
	os.Args = args

	return adminURL
}

func getDemoStatus(t *testing.T, admin string) (status api.Status) {
	t.Helper()

	code, body := callDemo(t, admin, http.MethodGet, "/api/v1/status", "")
	require.Equal(t, http.StatusOK, code, "%s", body)
	require.NoError(t, json.Unmarshal(body, &status))

	return status
}

func callDemo(t *testing.T, admin, method, path, body string) (code int, answer []byte) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, admin+path, strings.NewReader(body))
	require.NoError(t, err)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	answer, err = io.ReadAll(res.Body)
	require.NoError(t, err)

	return res.StatusCode, answer
}
