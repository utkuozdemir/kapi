package policy_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

// settingsConfig has one object of each kind in the config files.
func settingsConfig() config.Config {
	cfg := config.Default()
	cfg.TrustedProxyListen = ":8081"
	cfg.TrustedHeader = "X-User"
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://mac:8000"}}
	cfg.Pools = map[string]config.PoolConfig{"mac": {Name: "Mac"}}
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Policy.Budgets = map[string]config.BudgetConfig{"day": {Window: 24 * time.Hour, MaxActiveTime: time.Hour}}
	cfg.Models = map[string]config.ModelConfig{"mac/m1": {Tags: []string{"file"}}}

	return cfg
}

func TestObjectsSurviveARestart(t *testing.T) {
	t.Parallel()

	stateFile := filepath.Join(t.TempDir(), "state.yaml")
	eng, err := policy.New(settingsConfig(), stateFile, time.Now)
	require.NoError(t, err)

	id, err := eng.AddUpstream(policy.NewUpstream{
		Name: "Open Router", Type: "openrouter", APIKey: " secret ", Models: []string{"openai/*"},
		DefaultMemberAccess: config.MemberAccessDeny,
		ShortNames:          true,
	})
	require.NoError(t, err)
	require.Equal(t, "open_router", id)

	queue, turn := time.Duration(0), time.Minute
	pool := config.PoolConfig{
		Name: "Cloud", MaxConcurrentRequests: 3, QueueTimeout: &queue, TurnDuration: &turn, Memory: 5 << 30, // 5 GiB
	}
	require.NoError(t, eng.SetPool("open_router", pool))
	require.NoError(t, eng.SetBudget("5h", config.BudgetConfig{
		Window: 5 * time.Hour, MaxActiveTime: time.Hour, Enforce: new(false),
	}))
	eng.UpdateDiscoveredModels([]string{"open_router/openai/gpt"})
	details := config.ModelConfig{Kind: "chat", Memory: 1 << 30, ContextWindow: new(1000)} // 1 GiB
	require.NoError(t, eng.SetModelDetails("open_router/openai/gpt", details))

	bob, err := eng.AddUser("", policy.UserEdit{Name: new("Bob B."), Identity: new("bob@example.com")})
	require.NoError(t, err)
	require.Equal(t, "bob_b", bob)
	_, key, err := eng.CreateAPIKey(bob, "laptop")
	require.NoError(t, err)

	raw, err := os.ReadFile(stateFile)
	require.NoError(t, err)
	require.NotContains(t, string(raw), key)

	eng, err = policy.New(settingsConfig(), stateFile, time.Now)
	require.NoError(t, err)
	require.Empty(t, eng.StartupWarnings())
	cfg := eng.Config()
	require.Equal(t, "https://openrouter.ai/api/v1", cfg.Upstreams["open_router"].URL)
	require.Equal(t, "secret", cfg.Upstreams["open_router"].APIKey)
	require.Equal(t, []string{"openai/*"}, cfg.Upstreams["open_router"].Models)
	require.Equal(t, []string{"open_router"}, cfg.DefaultUpstreams)
	require.Equal(t, pool, cfg.Pools["open_router"])
	require.Equal(t, details, cfg.Models["open_router/openai/gpt"])
	require.False(t, cfg.Policy.Budgets["5h"].EnforcedFor(config.RoleMember))

	owner, ok := eng.AuthenticateRuntimeKey([]byte(key))
	require.True(t, ok)
	require.Equal(t, bob, owner.UserID)
	signedIn, ok := eng.LookupTrustedIdentity("BOB@example.com")
	require.True(t, ok)
	require.Equal(t, bob, signedIn.UserID)
}

func TestDefaultNameOfAPoolIsNotSaved(t *testing.T) {
	t.Parallel()

	cfg := settingsConfig()
	cfg.Upstreams["plain"] = config.UpstreamConfig{URL: "http://127.0.0.1:8009"}
	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	require.NoError(t, eng.SetPool("plain", config.PoolConfig{Name: "plain", MaxConcurrentRequests: 2}))
	require.Equal(t, config.PoolConfig{MaxConcurrentRequests: 2}, eng.Config().Pools["plain"])
}

func TestConfigFileObjectsCannotBeChanged(t *testing.T) {
	t.Parallel()

	eng, err := policy.New(settingsConfig(), "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})

	for name, change := range map[string]func() error{
		"upstream":        func() error { return eng.UpdateUpstream("mac", policy.UpstreamEdit{Name: new("x")}) },
		"delete upstream": func() error { return eng.DeleteUpstream("mac") },
		"pool":            func() error { return eng.SetPool("mac", config.PoolConfig{Name: "x"}) },
		"budget":          func() error { return eng.SetBudget("day", config.BudgetConfig{Window: time.Hour, MaxActiveTime: 1}) },
		"delete budget":   func() error { return eng.DeleteBudget("day") },
		"model":           func() error { return eng.SetModelDetails("mac/m1", config.ModelConfig{}) },
		"user":            func() error { return eng.UpdateUser("alice", policy.UserEdit{Name: new("x")}) },
		"delete user":     func() error { return eng.DeleteUser("alice") },
	} {
		require.ErrorIs(t, change(), policy.ErrConfigOwned, name)
	}

	// The switches work for all objects, and an API key belongs to kapi also when its user does not.
	require.NoError(t, eng.SetPoolCapacity("mac", 2, nil))
	_, _, err = eng.CreateAPIKey("alice", "laptop")
	require.NoError(t, err)
}

func TestInvalidChangesHaveNoEffect(t *testing.T) {
	t.Parallel()

	eng, err := policy.New(settingsConfig(), "", time.Now)
	require.NoError(t, err)
	before := eng.Config()

	add := func(id string, uc config.UpstreamConfig) error {
		uc.Name = "New"
		_, err := eng.AddUpstream(policy.NewUpstream{ID: id, UpstreamConfig: uc})

		return err
	}
	require.ErrorIs(t, add("mac", config.UpstreamConfig{URL: "http://a"}), policy.ErrExists)
	require.ErrorIs(t, add("a/b", config.UpstreamConfig{URL: "http://a"}), policy.ErrInvalidSetting)
	require.ErrorIs(t, add("", config.UpstreamConfig{Type: "generic"}), policy.ErrInvalidSetting)
	require.ErrorIs(t, add("", config.UpstreamConfig{URL: "http://user@a"}), policy.ErrInvalidSetting)
	require.ErrorIs(t, add("", config.UpstreamConfig{URL: "http://a", Pool: "none"}), policy.ErrInvalidSetting)
	require.ErrorIs(t, eng.SetPool("none", config.PoolConfig{}), policy.ErrPoolNotFound)
	require.ErrorIs(t, eng.SetBudget("x", config.BudgetConfig{Window: time.Hour, MaxActiveTime: 0}),
		policy.ErrInvalidSetting)
	eng.UpdateDiscoveredModels([]string{"mac/m"})
	require.ErrorIs(
		t,
		eng.SetModelDetails("mac/m", config.ModelConfig{URL: "http://me@a/m"}),
		policy.ErrInvalidSetting,
	)
	require.ErrorIs(t, eng.SetModelDetails("mac/none", config.ModelConfig{Tags: []string{"x"}}), policy.ErrUnknownModel)
	_, err = eng.AddUser("", policy.UserEdit{Name: new("alice")})
	require.ErrorIs(t, err, policy.ErrDisplayNameTaken)
	_, err = eng.AddUser("", policy.UserEdit{Name: new("Bob"), Role: new(config.Role("owner"))})
	require.ErrorIs(t, err, policy.ErrInvalidSetting)

	require.Equal(t, before, eng.Config())
}

// An object without effect at the start must not make the checks of its next change weaker.
func TestInvalidSavedObjectsCanOnlyBeReplacedByValidOnes(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`version: 1
budgets: {old: {window: 1s, max_active_time: 1m}}
pools: {mac: {max_concurrent_requests: -1}}
`), 0o600))
	cfg := settingsConfig()
	cfg.Pools = nil
	eng, err := policy.New(cfg, path, time.Now)
	require.NoError(t, err)

	require.ErrorIs(t, eng.SetBudget("old", config.BudgetConfig{Window: time.Second, MaxActiveTime: time.Minute}),
		policy.ErrInvalidSetting)
	require.ErrorIs(t, eng.SetPool("mac", config.PoolConfig{MaxConcurrentRequests: -2}), policy.ErrInvalidSetting)
	require.NoError(t, eng.SetBudget("old", config.BudgetConfig{Window: time.Hour, MaxActiveTime: time.Minute}))
	require.Contains(t, eng.Config().Policy.Budgets, "old")
}

// The API key of an upstream must not reach another server only because somebody changed the address.
func TestNewAddressRemovesTheAPIKey(t *testing.T) {
	t.Parallel()

	eng, err := policy.New(settingsConfig(), "", time.Now)
	require.NoError(t, err)
	id, err := eng.AddUpstream(policy.NewUpstream{
		Name: "a", URL: "http://a:8000", APIKey: "secret",
	})
	require.NoError(t, err)
	key := func() string { return eng.Config().Upstreams[id].APIKey }

	require.NoError(t, eng.UpdateUpstream(id, policy.UpstreamEdit{Name: new("b"), URL: new("http://a:8000/")}))
	require.Equal(t, "secret", key())
	require.NoError(t, eng.UpdateUpstream(id, policy.UpstreamEdit{URL: new("http://b:8000")}))
	require.Empty(t, key())
	require.NoError(t, eng.UpdateUpstream(id, policy.UpstreamEdit{URL: new("http://c:8000"), APIKey: new("other")}))
	require.Equal(t, "other", key())

	// The type decides the address when there is none.
	require.NoError(t, eng.UpdateUpstream(id, policy.UpstreamEdit{Type: new("openai"), URL: new(""), APIKey: new("k")}))
	require.NoError(t, eng.UpdateUpstream(id, policy.UpstreamEdit{Type: new("openrouter")}))
	require.Empty(t, key())
}

func TestDeletedUpstreamStopsItsRequests(t *testing.T) {
	t.Parallel()

	eng, err := policy.New(settingsConfig(), "", time.Now)
	require.NoError(t, err)
	_, err = eng.AddUpstream(policy.NewUpstream{
		Name: "gpu", URL: "http://gpu", DefaultMemberAccess: config.MemberAccessAllow,
	})
	require.NoError(t, err)
	require.NoError(t, eng.SetPool("gpu", config.PoolConfig{Name: "gpu", MaxConcurrentRequests: 1}))
	eng.UpdateDiscoveredModels([]string{"mac/m1", "gpu/m1"})
	require.NoError(t, eng.SetModelMemberEnabled("gpu/m1", false))
	bob, err := eng.AddUser("", policy.UserEdit{Name: new("Bob")})
	require.NoError(t, err)
	client, _, err := eng.CreateAPIKey("alice", "a")
	require.NoError(t, err)
	require.False(t, eng.IsModelAllowedForUser(bob, "gpu/m1"))

	canceled := make(chan struct{})
	_, lease := eng.AdmitWait(
		t.Context(),
		"alice",
		client.ID,
		"gpu/m1",
		func() { close(canceled) },
		policy.AdmitOptions{},
	)
	require.NotNil(t, lease)
	waiting := make(chan policy.Decision, 1)
	go func() {
		dec, _ := eng.AdmitWait(t.Context(), "alice", client.ID, "gpu/m1", func() {}, policy.AdmitOptions{})
		waiting <- dec
	}()
	require.Eventually(t, func() bool { return len(eng.Snapshot().QueuedRequests) == 1 }, time.Second, time.Millisecond)

	require.NoError(t, eng.DeleteUpstream("gpu"))
	<-canceled
	require.False(t, (<-waiting).Allowed)
	lease.Release()
	require.Equal(t, []string{"mac/m1"}, eng.Snapshot().DiscoveredModels)
	require.Empty(t, eng.Snapshot().StaleModels)
	require.Len(t, eng.Snapshot().Pools, 1)
}

func TestDefaultMemberAccessOfAnUpstream(t *testing.T) {
	t.Parallel()

	cfg := settingsConfig()
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users["bob"] = config.UserConfig{Name: "Bob", Role: config.RoleMember}
	cfg.Upstreams["paid"] = config.UpstreamConfig{
		URL: "http://paid", Type: "openai", DefaultMemberAccess: config.MemberAccessDeny,
	}
	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1", "paid/m1"})

	require.True(t, eng.IsModelAllowedForUser("bob", "mac/m1"))
	require.False(t, eng.IsModelAllowedForUser("bob", "paid/m1"))
	require.True(t, eng.IsModelAllowedForUser("alice", "paid/m1"))
}

// When a longer budget is added, the history must not be counted a second time.
func TestSeedBudgetUsageBefore(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	eng, err := policy.New(settingsConfig(), "", func() time.Time { return now })
	require.NoError(t, err)
	minute := func(ago time.Duration) int64 { return now.Add(-ago).Unix() / 60 }
	history := []policy.ActiveTimeBucket{
		{UserID: "alice", Minute: minute(time.Hour), DurationNs: int64(time.Minute)},
		{UserID: "alice", Minute: minute(48 * time.Hour), DurationNs: int64(time.Minute)},
	}
	eng.SeedBudgetUsage(history)
	require.NoError(t, eng.SetBudget("week", config.BudgetConfig{Window: 168 * time.Hour, MaxActiveTime: time.Hour}))
	eng.SeedBudgetUsageBefore(history, now.Add(-24*time.Hour))
	eng.SeedBudgetUsageBefore(history, now.Add(-24*time.Hour))

	used := map[string]float64{}
	for _, b := range eng.StatusForUser("alice", "").Budgets {
		used[b.ID] = b.UsedSeconds
	}
	require.Equal(t, map[string]float64{"day": 60, "week": 120}, used)
}

// The history is read again for the first budget, so the usage from before must not stay.
func TestDeletedLastBudgetForgetsUsage(t *testing.T) {
	t.Parallel()

	cfg := settingsConfig()
	cfg.Policy.Budgets = nil
	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	day := config.BudgetConfig{Window: 24 * time.Hour, MaxActiveTime: time.Hour}
	history := []policy.ActiveTimeBucket{
		{UserID: "alice", Minute: time.Now().Add(-time.Hour).Unix() / 60, DurationNs: int64(time.Minute)},
	}
	for range 2 {
		require.NoError(t, eng.SetBudget("day", day))
		eng.SeedBudgetUsageBefore(history, time.Time{})
		require.InDelta(t, 60, eng.StatusForUser("alice", "").Budgets[0].UsedSeconds, 0.001)
		require.NoError(t, eng.DeleteBudget("day"))
	}
}

// A running request takes its slot along when its upstream moves to another pool.
func TestMovedUpstreamKeepsItsRunningRequests(t *testing.T) {
	t.Parallel()

	eng, err := policy.New(settingsConfig(), "", time.Now)
	require.NoError(t, err)
	for _, name := range []string{"a", "b"} {
		_, err = eng.AddUpstream(policy.NewUpstream{
			Name: name, URL: "http://" + name, DefaultMemberAccess: config.MemberAccessAllow,
		})
		require.NoError(t, err)
	}
	require.NoError(
		t,
		eng.SetPool("b", config.PoolConfig{MaxConcurrentRequests: 1, QueueTimeout: new(time.Duration(0))}),
	)
	eng.UpdateDiscoveredModels([]string{"a/m", "b/m"})
	client, _, err := eng.CreateAPIKey("alice", "a")
	require.NoError(t, err)

	_, lease := eng.Admit("alice", client.ID, "a/m", nil)
	require.NotNil(t, lease)
	require.NoError(t, eng.UpdateUpstream("a", policy.UpstreamEdit{Pool: new("b")}))
	dec, _ := eng.Admit("alice", client.ID, "b/m", nil)
	require.False(t, dec.Allowed)
	lease.Release()
	dec, lease = eng.Admit("alice", client.ID, "b/m", nil)
	require.True(t, dec.Allowed)
	lease.Release()
}

func TestGeneratedIDSkipsRemovedUsers(t *testing.T) {
	t.Parallel()

	eng, err := policy.New(settingsConfig(), "", time.Now)
	require.NoError(t, err)
	add := func(id string) string {
		got, err := eng.AddUser(id, policy.UserEdit{Name: new("Bob")})
		require.NoError(t, err)

		return got
	}
	require.Equal(t, "bob", add(""))
	require.NoError(t, eng.DeleteUser("bob"))
	require.Equal(t, "bob_2", add(""), "a new Bob must not see the history of the old one")
	require.NoError(t, eng.DeleteUser("bob_2"))
	require.Equal(t, "bob", add("bob"), "an ID in the request brings the old user back")
}

func TestUpstreamsStayInPoolOfRemovedUpstream(t *testing.T) {
	t.Parallel()

	eng, err := policy.New(settingsConfig(), "", time.Now)
	require.NoError(t, err)
	first, err := eng.AddUpstream(policy.NewUpstream{
		Name: "GPU", Type: "vllm", URL: "http://gpu:8000", DefaultMemberAccess: config.MemberAccessAllow,
	})
	require.NoError(t, err)
	second, err := eng.AddUpstream(policy.NewUpstream{
		Name:                "Images",
		Type:                "generic",
		URL:                 "http://gpu:9000",
		Pool:                first,
		DefaultMemberAccess: config.MemberAccessAllow,
	})
	require.NoError(t, err)
	require.NoError(t, eng.SetPoolCapacity(first, 4, nil))
	require.NoError(t, eng.DeleteUpstream(first))

	cfg := eng.Config()
	require.NoError(t, cfg.Validate())
	require.Equal(t, first, cfg.Upstreams[second].Pool)
	require.Equal(t, "GPU", cfg.Pools[first].Name)
	require.Equal(t, 4, cfg.Pools[first].MaxConcurrentRequests)

	again, err := eng.AddUpstream(policy.NewUpstream{
		Name: "GPU", Type: "vllm", URL: "http://gpu:8000", DefaultMemberAccess: config.MemberAccessAllow,
	})
	require.NoError(t, err)
	require.Equal(t, first, again, "the models must get their old names back")
}

func TestPoolDoesNotSaveDefaults(t *testing.T) {
	t.Parallel()

	eng, err := policy.New(settingsConfig(), "", time.Now)
	require.NoError(t, err)
	id, err := eng.AddUpstream(policy.NewUpstream{
		Name: "GPU", Type: "vllm", URL: "http://gpu:8000", DefaultMemberAccess: config.MemberAccessAllow,
	})
	require.NoError(t, err)
	require.NoError(t, eng.SetPool(id, config.PoolConfig{
		Name:                  " GPU ",
		MaxConcurrentRequests: 2,
		QueueTimeout:          new(4 * time.Minute),
		TurnDuration:          new(30 * time.Second),
	}))
	require.Equal(t, config.PoolConfig{MaxConcurrentRequests: 2}, eng.Config().Pools[id])
}

func FuzzSettings(f *testing.F) {
	f.Add("gpu", "GPU", "http://gpu:8000", "openai/*", "Bob", "5h", int64(time.Hour), int64(time.Minute))
	f.Add("", "", "://", "*", "", "", int64(0), int64(-1))
	f.Add("mac", "é", "http://a/v1?x=1", "", "alice", "day", int64(1), int64(1))

	f.Fuzz(func(t *testing.T, id, name, url, pattern, user, budget string, window, active int64) {
		eng, err := policy.New(settingsConfig(), "", time.Now)
		require.NoError(t, err)

		uid, err := eng.AddUpstream(policy.NewUpstream{
			ID: id, ShortNames: true,
			Name: name, URL: url, Models: []string{pattern}, APIKey: "k",
		})
		if err == nil {
			require.True(t, config.IsValidID(uid))
			require.NoError(t, eng.UpdateUpstream(uid, policy.UpstreamEdit{Name: new("other")}))
		}
		_ = eng.SetBudget(
			budget,
			config.BudgetConfig{Window: time.Duration(window), MaxActiveTime: time.Duration(active)},
		)
		if bob, err := eng.AddUser(id, policy.UserEdit{Name: &user, Identity: &name}); err == nil {
			require.True(t, config.IsValidID(bob))
			require.NoError(t, eng.DeleteUser(bob))
		}

		// What was accepted must also be valid after a restart, and the objects of the config files never change.
		cfg := eng.Config()
		require.NoError(t, cfg.Validate())
		require.Equal(t, "http://mac:8000", cfg.Upstreams["mac"].URL)
		if err == nil {
			require.NoError(t, eng.DeleteUpstream(uid))
		}
	})
}
