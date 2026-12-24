package mcpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func newMCPTestServer(t *testing.T, role config.MCPRole) (*httptest.Server, *policy.Engine) {
	t.Helper()

	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
	cfg.DefaultUpstreams = []string{"mac"}
	cfg.MCP.Role = role
	cfg.Policy.Budgets = map[string]config.BudgetConfig{"session": {Window: time.Hour, MaxActiveTime: time.Minute}}
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "k"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})

	store, err := activity.Open(activity.Options{Path: ":memory:", Capacity: 50})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	srv, err := admin.New(eng, nil, store, nil)
	require.NoError(t, err)
	srv.SetMeta(admin.Meta{Version: "test", Config: &cfg})
	require.NoError(t, srv.SetMCPRole(role))

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	return ts, eng
}

func mcpPost(t *testing.T, url, origin string, body any) (int, map[string]any) {
	t.Helper()

	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(raw))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	var parsed map[string]any
	if len(bytes.TrimSpace(respBody)) > 0 && strings.Contains(resp.Header.Get("Content-Type"), "json") {
		require.NoError(t, json.Unmarshal(respBody, &parsed))
	}

	return resp.StatusCode, parsed
}

func TestMCPRoles(t *testing.T) {
	roSrv, roEng := newMCPTestServer(t, config.MCPRoleViewer)
	mcpURL := roSrv.URL + "/mcp"

	// GET and DELETE return 405 in stateless mode.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, mcpURL, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)

	// Any Origin header is rejected with 403.
	status, _ := mcpPost(t, mcpURL, "http://evil.example", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "test", "version": "1"},
		},
	})
	require.Equal(t, http.StatusForbidden, status)

	// Initialize succeeds.
	status, out := mcpPost(t, mcpURL, "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "test", "version": "1"},
		},
	})
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, out, "result")

	// Read-only mode exposes exactly 6 read tools.
	status, out = mcpPost(t, mcpURL, "", map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/list",
	})
	require.Equal(t, http.StatusOK, status)
	result := out["result"].(map[string]any)
	tools := result["tools"].([]any)
	require.Len(t, tools, 6)

	// Read tool succeeds.
	status, out = mcpPost(t, mcpURL, "", map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": "get_status", "arguments": map[string]any{}},
	})
	require.Equal(t, http.StatusOK, status)
	callRes := out["result"].(map[string]any)
	require.NotEqual(t, true, callRes["isError"])

	// Write tool is rejected in read-only mode.
	status, out = mcpPost(t, mcpURL, "", map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{"name": "enable_maintenance", "arguments": map[string]any{}},
	})
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, out, "error")
	require.False(t, roEng.Snapshot().Maintenance)

	// Read-write mode exposes all tools and executes validated writes.
	rwSrv, rwEng := newMCPTestServer(t, config.MCPRoleOperator)
	rwURL := rwSrv.URL + "/mcp"

	status, out = mcpPost(t, rwURL, "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
	})
	require.Equal(t, http.StatusOK, status)
	rwTools := out["result"].(map[string]any)["tools"].([]any)
	require.Len(t, rwTools, 23)

	toolNames := make(map[string]bool, len(rwTools))
	for _, item := range rwTools {
		toolNames[item.(map[string]any)["name"].(string)] = true
	}
	require.True(t, toolNames["set_pool_capacity"])
	require.True(t, toolNames["reset_pool_capacity"])

	status, out = mcpPost(t, rwURL, "", map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{
			"name":      "enable_maintenance",
			"arguments": map[string]any{"reason": "mcp-test"},
		},
	})
	require.Equal(t, http.StatusOK, status)
	require.NotEqual(t, true, out["result"].(map[string]any)["isError"])
	require.True(t, rwEng.Snapshot().Maintenance)

	status, out = mcpPost(t, rwURL, "", map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{
			"name":      "set_budget_enforced",
			"arguments": map[string]any{"user": "alice", "budget": "session", "enforced": false},
		},
	})
	require.Equal(t, http.StatusOK, status)
	require.NotEqual(t, true, out["result"].(map[string]any)["isError"])
	require.False(t, rwEng.StatusForUser("alice", "").Budgets[0].Enforced)
}

func FuzzMCPHandler(f *testing.F) {
	f.Add("POST", "", []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	f.Add("GET", "", []byte(``))
	f.Add("POST", "http://evil.example", []byte(`{}`))
	f.Add("POST", "", []byte(`{bad json`))

	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
	cfg.DefaultUpstreams = []string{"mac"}
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleMember}}
	cfg.Clients = map[string]config.ClientConfig{"c": {User: "alice", Key: "k"}}
	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(f, err)
	srv, err := admin.New(eng, nil, nil, nil)
	require.NoError(f, err)
	require.NoError(f, srv.SetMCPRole(config.MCPRoleOperator))
	handler := srv.Handler()

	f.Fuzz(func(_ *testing.T, method, origin string, body []byte) {
		switch method {
		case http.MethodPost, http.MethodGet, http.MethodDelete:
		default:
			method = http.MethodPost
		}
		req := httptest.NewRequestWithContext(context.Background(), method, "/mcp", bytes.NewReader(body))
		req.Host = "localhost"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rw := httptest.NewRecorder()
		handler.ServeHTTP(rw, req)
	})
}
