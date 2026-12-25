package demo_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/demo"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func TestSeedFillsUsageLimits(t *testing.T) {
	servers := demo.StartServers()
	defer servers.Close()

	cfg := demo.BuildConfig(":18080", ":18090", servers)
	require.NoError(t, cfg.Validate())

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	state := demo.BuildState(servers, now)
	eng := policy.NewInMemory(cfg, state, func() time.Time { return now })
	require.Empty(t, eng.StartupWarnings())
	for id, upstream := range state.Upstreams {
		require.NoError(
			t,
			eng.UpdateUpstream(id, policy.UpstreamEdit{Name: &upstream.Name}),
			"the UI can change %s",
			id,
		)
	}

	store, err := activity.Open(activity.Options{
		Path: ":memory:", Capacity: demo.ActivityCapacity, Now: func() time.Time { return now },
	})
	require.NoError(t, err)
	defer func() { _ = store.Close() }()

	require.NoError(t, demo.Seed(store, eng, now))
	require.True(t, eng.IsModelAllowedForUser("carol", "openrouter/mistralai/mistral-5-flash"))
	require.False(t, eng.IsModelAllowedForUser("carol", "openrouter/anthropic/claude-sonnet-5.6"))
	t.Logf("%d requests", store.Count())
	require.Less(t, store.Count(), demo.ActivityCapacity)

	usage := func(window time.Duration) activity.UsageReport {
		return store.Usage(activity.UsageQuery{Since: now.Add(-window), Until: now, GroupBy: activity.GroupByUser})
	}

	month := usage(30 * 24 * time.Hour)
	require.Len(t, month.Users, 7)
	require.Len(t, month.Kinds, 4)
	require.Greater(t, month.Summary.CacheHitRate, 0.8)

	// Carol is the only user at the limit of 45 minutes per 5 hours.
	for _, u := range usage(5 * time.Hour).Users {
		t.Logf("5h %s: %d requests, %.1f min", u.UserID, u.Requests, u.ActiveSeconds/60)
		if u.UserID == "carol" {
			require.GreaterOrEqual(t, u.ActiveSeconds, 2700.0)
		} else {
			require.Less(t, u.ActiveSeconds, 2600.0)
		}
	}
	for _, u := range usage(7 * 24 * time.Hour).Users {
		t.Logf("7d %s: %d requests, %.1f min", u.UserID, u.Requests, u.ActiveSeconds/60)
		require.Less(t, u.ActiveSeconds, 21600.0)
	}
}

func TestTrafficContinuesAfterCanceledRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	seen := make(chan string, 10)
	demo.StartTraffic(ctx, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case seen <- r.Header.Get("Authorization"):
		case <-ctx.Done():
		}
		panic(http.ErrAbortHandler) // the proxy ends a canceled stream this way
	}))

	for _, want := range []string{"Bearer kapi_demo_alice_opencode", "Bearer kapi_demo_david_cline"} {
		select {
		case key := <-seen:
			require.Equal(t, want, key)
		case <-time.After(10 * time.Second):
			t.Fatal("no request was sent")
		}
	}
}
