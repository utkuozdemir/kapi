package ctl_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/ctl"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func newTestAdminServer(t *testing.T) (*httptest.Server, *policy.Engine) {
	t.Helper()

	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
	cfg.DefaultUpstreams = []string{"mac"}
	cfg.Policy.MaxUserAPIKeys = 5
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Policy.Budgets = map[string]config.BudgetConfig{
		"session": {Window: 5 * time.Hour, MaxActiveTime: time.Hour},
	}
	cfg.Users = map[string]config.UserConfig{
		"admin": {Name: "Admin", Role: config.RoleAdmin},
		"alice": {Name: "Alice", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"admin_cli": {User: "admin", Key: "k-admin"},
		"alice_cli": {User: "alice", Key: "k-alice"},
	}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/org/model-a", "mac/model-b"})

	store, err := activity.Open(activity.Options{Path: ":memory:", Capacity: 100})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	store.Record(activity.Record{
		UserID:   "alice",
		UserName: "Alice",
		ClientID: "alice_cli",
		Model:    "mac/org/model-a",
		Endpoint: "/v1/chat/completions",
		Status:   200,
	})

	srv, err := admin.New(eng, nil, store, nil)
	require.NoError(t, err)
	srv.SetMeta(admin.Meta{Version: "test", Config: &cfg})

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	return ts, eng
}

func runCTL(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := ctl.Run(context.Background(), args, &stdout, &stderr)

	return code, stdout.String(), stderr.String()
}

func TestCTLCommandsAndExitCodes(t *testing.T) {
	ts, eng := newTestAdminServer(t)
	t.Setenv("KAPI_ADMIN_URL", ts.URL)

	// Table status and JSON status.
	code, out, errOut := runCTL(t, "status")
	require.Equal(t, 0, code, errOut)
	require.Contains(t, out, "kapi test")
	require.Contains(t, out, "mac/org/model-a")

	code, out, errOut = runCTL(t, "--json", "status")
	require.Equal(t, 0, code, errOut)
	var parsed map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &parsed))

	// Config read.
	code, out, errOut = runCTL(t, "config")
	require.Equal(t, 0, code, errOut)
	require.Contains(t, out, "admin_cli")

	// Access levels.
	code, out, errOut = runCTL(t, "user", "access", "alice", "exclusive", "--pool", "mac", "--duration", "30m")
	require.Equal(t, 0, code, errOut)
	require.Empty(t, out)
	code, out, errOut = runCTL(t, "status")
	require.Equal(t, 0, code, errOut)
	require.Contains(t, out, "exclusive for Alice (until ")
	code, _, errOut = runCTL(t, "user", "access", "alice", "top", "--pool", "mac", "--indefinite")
	require.Equal(t, 0, code, errOut)
	require.Equal(t, policy.AccessLevelTop, eng.Snapshot().Pools[0].AccessLevels[0].Level)
	require.Zero(t, eng.Snapshot().Pools[0].AccessLevels[0].Until)
	code, _, errOut = runCTL(t, "user", "access", "alice", "normal", "--pool", "mac")
	require.Equal(t, 0, code, errOut)
	require.Empty(t, eng.Snapshot().Pools[0].AccessLevels)

	// Maintenance.
	code, _, errOut = runCTL(t, "maintenance", "on", "--reason", "upgrade")
	require.Equal(t, 0, code, errOut)
	code, _, errOut = runCTL(t, "maintenance", "off")
	require.Equal(t, 0, code, errOut)

	// User controls.
	code, _, errOut = runCTL(t, "user", "pause", "alice", "--duration", "1h")
	require.Equal(t, 0, code, errOut)
	code, _, errOut = runCTL(t, "user", "resume", "alice")
	require.Equal(t, 0, code, errOut)
	code, _, errOut = runCTL(t, "user", "reset-budgets", "alice")
	require.Equal(t, 0, code, errOut)
	for _, state := range []string{"off", "on"} {
		code, _, errOut = runCTL(t, "user", "enforce-budget", "alice", "session", state)
		require.Equal(t, 0, code, errOut)
		require.Equal(t, state == "on", eng.StatusForUser("alice", "alice_cli").Budgets[0].Enforced)
	}
	code, _, _ = runCTL(t, "user", "enforce-budget", "alice", "session", "maybe")
	require.NotEqual(t, 0, code)
	code, _, _ = runCTL(t, "user", "enforce-budget", "alice", "missing", "off")
	require.Equal(t, 1, code)

	// Announcements.
	code, out, errOut = runCTL(t, "announcement", "add", "Mac update", "--text", "**Saturday**", "--duration", "2d")
	require.Equal(t, 0, code, errOut)
	require.Equal(t, "mac_update\n", out)
	code, out, errOut = runCTL(t, "announcement", "list")
	require.Equal(t, 0, code, errOut)
	require.Contains(t, out, "Mac update")
	code, _, errOut = runCTL(t, "announcement", "update", "mac_update", "Done")
	require.Equal(t, 0, code, errOut)
	updated := eng.Snapshot().Announcements[0]
	require.Equal(t, "Done", updated.Title)
	require.Equal(t, "**Saturday**", updated.Text)
	require.NotNil(t, updated.Until)
	code, _, errOut = runCTL(t, "announcement", "update", "mac_update", "Done", "--text", "")
	require.Equal(t, 0, code, errOut)
	require.Empty(t, eng.Snapshot().Announcements[0].Text)
	code, _, _ = runCTL(t, "announcement", "add", "two", "titles")
	require.Equal(t, 2, code)
	code, _, errOut = runCTL(t, "announcement", "delete", "mac_update")
	require.Equal(t, 0, code, errOut)
	require.Empty(t, eng.Snapshot().Announcements)

	// Model ID containing slash works cleanly.
	code, _, errOut = runCTL(t, "model", "deny", "mac/org/model-a", "--clear-overrides")
	require.Equal(t, 0, code, errOut)
	code, _, errOut = runCTL(t, "model", "allow", "mac/org/model-a")
	require.Equal(t, 0, code, errOut)
	code, _, errOut = runCTL(t, "model", "access", "alice", "mac/org/model-a", "deny")
	require.Equal(t, 0, code, errOut)

	// Request cancel-running.
	code, out, errOut = runCTL(t, "request", "cancel-running")
	require.Equal(t, 0, code, errOut)
	require.Contains(t, out, "Canceled 0 requests")

	// Activity & usage.
	code, out, errOut = runCTL(t, "activity", "--limit", "5")
	require.Equal(t, 0, code, errOut)
	require.Contains(t, out, "mac/org/model-a")

	code, out, errOut = runCTL(t, "activity", "get", "1")
	require.Equal(t, 0, code, errOut)
	require.Contains(t, out, "alice_cli")

	code, out, errOut = runCTL(t, "usage", "--range", "24h", "--group-by", "client")
	require.Equal(t, 0, code, errOut)
	require.Contains(t, out, "alice_cli")

	code, out, errOut = runCTL(t, "usage", "--shared")
	require.Equal(t, 0, code, errOut)
	require.NotEmpty(t, out)

	// Revoke runtime client key.
	cl, _, err := eng.CreateUserAPIKey("alice", "laptop")
	require.NoError(t, err)
	code, _, errOut = runCTL(t, "client", "delete", cl.ID)
	require.Equal(t, 0, code, errOut)

	// API error returns exit 1 and JSON error body with --json.
	code, _, errOut = runCTL(t, "--json", "client", "delete", cl.ID)
	require.Equal(t, 1, code)
	require.True(t, strings.HasPrefix(strings.TrimSpace(errOut), "{"))

	// Static user delete/rename return conflict (exit 1).
	code, _, _ = runCTL(t, "user", "delete", "alice")
	require.Equal(t, 1, code)
	code, _, _ = runCTL(t, "user", "rename", "alice", "Alicia")
	require.Equal(t, 1, code)
	code, _, _ = runCTL(t, "user", "rename", "alice")
	require.Equal(t, 2, code)

	// Usage error returns exit 2.
	for _, args := range [][]string{
		{"user", "access"},
		{"user", "access", "alice"},
		{"user", "access", "alice", "high"}, // without a pool
		{"user", "access", "alice", "highest", "--pool", "mac"},
		{"user", "access", "alice", "high", "--pool", "mac", "--duration", "soon"},
	} {
		code, _, _ = runCTL(t, args...)
		require.Equal(t, 2, code, args)
	}
	code, _, _ = runCTL(t, "usage", "--shared", "--group-by", "user")
	require.Equal(t, 2, code)
	code, _, _ = runCTL(t, "unknown-cmd")
	require.Equal(t, 2, code)
}

func TestCTLRefusesRedirects(t *testing.T) {
	targetHit := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHit = true
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirector.Close()

	code, _, _ := runCTL(t, "--admin-url", redirector.URL, "--header", "X-Proxy-Auth: secret", "maintenance", "off")
	require.Equal(t, 1, code)
	require.False(t, targetHit)
}

func TestCTLCustomHeaderAndReverseProxyPrefix(t *testing.T) {
	var seenAuth, seenPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("X-Proxy-Auth")
		seenPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"1"}`))
	}))
	defer ts.Close()

	code, _, errOut := runCTL(t, "--admin-url", ts.URL+"/kapi", "--header", "X-Proxy-Auth: tok", "--json", "status")
	require.Equal(t, 0, code, errOut)
	require.Equal(t, "tok", seenAuth)
	require.Equal(t, "/kapi/api/v1/status", seenPath)
}
