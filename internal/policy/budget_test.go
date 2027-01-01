package policy_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func budgetTestConfig() config.Config {
	cfg := testConfig()
	cfg.Users["alice"] = config.UserConfig{Name: "Alice", Role: config.RoleAdmin}
	cfg.Users["bob"] = config.UserConfig{Name: "Bob", Role: config.RoleMember}
	cfg.Clients["alice_cli"] = config.ClientConfig{User: "alice", Key: "sk-alice"}
	cfg.Policy.Budgets = map[string]config.BudgetConfig{
		"session": {
			Window:        10 * time.Minute,
			MaxActiveTime: 30 * time.Second,
		},
		"weekly": {
			Window:        24 * time.Hour,
			MaxActiveTime: 2 * time.Minute,
		},
	}

	return cfg
}

func TestBudgetEnforcementAndReset(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	statePath := filepath.Join(t.TempDir(), "state.yaml")

	eng, err := policy.New(budgetTestConfig(), statePath, func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))

	// Seed 20s for bob (below 30s session limit) and 60s for alice (admin).
	eng.SeedBudgetUsage([]policy.ActiveTimeBucket{
		{
			UserID:     "bob",
			Minute:     now.Add(-5*time.Minute).UnixNano() / int64(time.Minute),
			DurationNs: int64(20 * time.Second),
		},
		{
			UserID:     "alice",
			Minute:     now.Add(-2*time.Minute).UnixNano() / int64(time.Minute),
			DurationNs: int64(60 * time.Second),
		},
	})

	// The usage of an admin is counted, but not blocked.
	dec, lease := eng.Admit("alice", "alice_cli", "mac/m1", nil)
	require.True(t, dec.Allowed)
	lease.Release()
	alice := eng.StatusForUser("alice", "alice_cli")
	require.True(t, alice.Pools[0].Available)
	require.InDelta(t, 2.0, alice.Budgets[0].Utilization, 0.001)
	require.False(t, alice.Budgets[0].Enforced)
	require.False(t, alice.Budgets[0].Exhausted)
	require.Zero(t, alice.Budgets[0].AvailableAt)

	// Bob runs a 15s request which exhausts the 30s session budget upon release.
	dec, lease = eng.Admit("bob", "bob_cli", "mac/m1", nil)
	require.True(t, dec.Allowed)
	now = now.Add(15 * time.Second)
	lease.Release()

	// Next request returns 429 budget_exceeded with NoRetry and no multi-minute Retry-After.
	dec, lease = eng.Admit("bob", "bob_cli", "mac/m1", nil)
	require.False(t, dec.Allowed)
	require.Nil(t, lease)
	require.Equal(t, http.StatusTooManyRequests, dec.HTTPStatus)
	require.Equal(t, "budget_exceeded", dec.Reason)
	require.True(t, dec.NoRetry)
	require.Equal(t, 0, dec.RetryAfterSeconds)
	require.Greater(t, dec.AvailableAt, now.Unix())

	// StatusForUser reports budget_exhausted.
	st := eng.StatusForUser("bob", "bob_cli")
	require.False(t, st.Pools[0].Available)
	require.Equal(t, "budget_exhausted", st.Pools[0].Status)
	require.NotNil(t, st.Pools[0].AvailableAt)
	require.Len(t, st.Budgets, 2)
	require.True(t, st.Budgets[0].Exhausted)

	// Reset persists watermark in state.yaml and immediately allows bob again.
	require.NoError(t, eng.ResetUserBudgets("bob"))
	dec, lease = eng.Admit("bob", "bob_cli", "mac/m1", nil)
	require.True(t, dec.Allowed)
	now = now.Add(5 * time.Second)
	lease.Release()

	// Restarting from statePath ignores pre-reset seeded usage.
	eng2, err := policy.New(budgetTestConfig(), statePath, func() time.Time { return now })
	require.NoError(t, err)
	eng2.UpdateDiscoveredModels([]string{"mac/m1"})
	require.NoError(t, eng2.SetModelMemberEnabled("mac/m1", true))
	eng2.SeedBudgetUsage([]policy.ActiveTimeBucket{
		{
			UserID:     "bob",
			Minute:     now.Add(-5*time.Minute).UnixNano() / int64(time.Minute),
			DurationNs: int64(25 * time.Second),
		},
		{UserID: "bob", Minute: now.UnixNano() / int64(time.Minute), DurationNs: int64(25 * time.Second)},
	})
	st2 := eng2.StatusForUser("bob", "bob_cli")
	require.True(t, st2.Pools[0].Available)
	require.Zero(t, st2.Budgets[0].UsedSeconds)
}

func TestBudgetEnforcedPerUser(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	statePath := filepath.Join(t.TempDir(), "state.yaml")
	allowed := func(eng *policy.Engine, user string) bool {
		dec, lease := eng.Admit(user, user+"_cli", "mac/m1", nil)
		if lease != nil {
			lease.Release()
		}

		return dec.Allowed
	}
	start := func(cfg config.Config) *policy.Engine {
		eng, err := policy.New(cfg, statePath, clock)
		require.NoError(t, err)
		require.Empty(t, eng.StartupWarnings())
		eng.UpdateDiscoveredModels([]string{"mac/m1"})
		require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))
		eng.RecordBudgetUsage("alice", now, 36*time.Second)
		eng.RecordBudgetUsage("bob", now, 36*time.Second)

		return eng
	}

	eng := start(budgetTestConfig())
	require.False(t, allowed(eng, "bob"))
	require.ErrorIs(t, eng.SetBudgetEnforced("nobody", "session", false), policy.ErrUnknownUser)
	require.ErrorIs(t, eng.SetBudgetEnforced("bob", "nothing", false), policy.ErrUnknownBudget)

	require.NoError(t, eng.SetBudgetEnforced("bob", "session", false))
	require.True(t, allowed(eng, "bob"))
	budgets := eng.StatusForUser("bob", "bob_cli").Budgets
	require.InDelta(t, 1.2, budgets[0].Utilization, 0.001)
	require.False(t, budgets[0].Enforced)
	require.True(t, budgets[1].Enforced, "the other budget is still enforced")

	require.NoError(t, eng.SetBudgetEnforced("alice", "session", true))
	require.False(t, allowed(eng, "alice"), "a budget can be enforced for an admin too")

	eng = start(budgetTestConfig())
	require.True(t, allowed(eng, "bob"), "the setting survives a restart")
	require.False(t, allowed(eng, "alice"))
	require.NoError(t, eng.SetBudgetEnforced("bob", "session", true))
	require.NoError(t, eng.SetBudgetEnforced("alice", "session", false))
	require.False(t, allowed(eng, "bob"))
	raw, err := os.ReadFile(statePath)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "budget_enforced", "defaults are not stored")

	cfg := budgetTestConfig()
	session := cfg.Policy.Budgets["session"]
	session.Enforce = new(false)
	cfg.Policy.Budgets["session"] = session
	eng = start(cfg)
	require.True(t, allowed(eng, "bob"), "the config changes the default for members")
	require.NoError(t, eng.SetBudgetEnforced("bob", "session", true))
	require.False(t, allowed(eng, "bob"))

	require.False(t, allowed(start(budgetTestConfig()), "bob"))
	require.False(t, allowed(start(cfg), "bob"), "the stored setting stays when the default changes")
}

func TestBudgetEnforcedSaveFailure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	require.NoError(t, os.Mkdir(dir, 0o700))
	eng, err := policy.New(budgetTestConfig(), filepath.Join(dir, "state.yaml"), time.Now)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(dir))
	require.NoError(t, os.WriteFile(dir, nil, 0o600))

	require.Error(t, eng.SetBudgetEnforced("bob", "session", false))
	require.True(t, eng.StatusForUser("bob", "bob_cli").Budgets[0].Enforced)
}

func TestBudgetRoundTwoInvariants(t *testing.T) {
	t.Run("out-of-order timestamps preserve sorted sums", func(t *testing.T) {
		now := time.Date(2026, 12, 20, 12, 5, 0, 0, time.UTC)
		eng, err := policy.New(budgetTestConfig(), "", func() time.Time { return now })
		require.NoError(t, err)

		eng.RecordBudgetUsage("bob", now.Add(-1*time.Minute), 12*time.Second)
		eng.RecordBudgetUsage("bob", now.Add(-4*time.Minute), 10*time.Second)
		eng.RecordBudgetUsage("bob", now.Add(-4*time.Minute), 5*time.Second)
		eng.RecordBudgetUsage("bob", now.Add(-2*time.Minute), 3*time.Second)

		st := eng.StatusForUser("bob", "bob_cli")
		require.InDelta(t, 30.0, st.Budgets[0].UsedSeconds, 0.001)
		require.True(t, st.Budgets[0].Exhausted)
		// Advancing to AvailableAt must clear the session budget.
		now = time.Unix(st.Budgets[0].AvailableAt, 0).UTC()
		stAfter := eng.StatusForUser("bob", "bob_cli")
		require.False(t, stAfter.Budgets[0].Exhausted)
	})

	t.Run("in-flight request straddling reset charges only post-reset duration", func(t *testing.T) {
		now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		eng, err := policy.New(budgetTestConfig(), "", func() time.Time { return now })
		require.NoError(t, err)
		eng.UpdateDiscoveredModels([]string{"mac/m1"})
		require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))

		dec, lease := eng.Admit("bob", "bob_cli", "mac/m1", nil)
		require.True(t, dec.Allowed)
		now = now.Add(20 * time.Second)
		require.NoError(t, eng.ResetUserBudgets("bob"))
		now = now.Add(7 * time.Second)
		lease.Release()

		st := eng.StatusForUser("bob", "bob_cli")
		require.InDelta(t, 7.0, st.Budgets[0].UsedSeconds, 0.001)
	})

	t.Run("RetryAfterSeconds rounds up fractional wait under 60s", func(t *testing.T) {
		now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		eng, err := policy.New(budgetTestConfig(), "", func() time.Time { return now })
		require.NoError(t, err)
		eng.UpdateDiscoveredModels([]string{"mac/m1"})
		require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))

		eng.RecordBudgetUsage("bob", now, 30*time.Second)
		// Window is 10m, bucket expires at 12:11:00. Set clock to 12:10:50.200 (9.8s wait).
		now = time.Date(2026, 12, 20, 12, 10, 50, 200000000, time.UTC)
		dec, _ := eng.Admit("bob", "bob_cli", "mac/m1", nil)
		require.False(t, dec.Allowed)
		require.Equal(t, http.StatusTooManyRequests, dec.HTTPStatus)
		require.Equal(t, 10, dec.RetryAfterSeconds)
	})
}

func FuzzBudgetLedger(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7})
	f.Add([]byte{1, 1, 1, 1, 2, 2, 3, 4, 0})

	f.Fuzz(func(t *testing.T, ops []byte) {
		now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		eng, err := policy.New(budgetTestConfig(), "", func() time.Time { return now })
		require.NoError(t, err)
		eng.UpdateDiscoveredModels([]string{"mac/m1"})
		require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))

		for _, op := range ops {
			switch op % 8 {
			case 0:
				eng.SeedBudgetUsage([]policy.ActiveTimeBucket{
					{
						UserID:     "bob",
						Minute:     now.Add(-time.Duration(op)*time.Minute).UnixNano() / int64(time.Minute),
						DurationNs: int64(op) * int64(time.Second),
					},
				})
			case 1:
				dec, lease := eng.Admit("bob", "bob_cli", "mac/m1", nil)
				if dec.Allowed && lease != nil {
					now = now.Add(time.Duration(op%25+1) * time.Second)
					lease.Release()
				}
			case 2:
				eng.RecordBudgetUsage("bob", now, time.Duration(op%40)*time.Second)
			case 3:
				now = now.Add(time.Duration(op%120+1) * time.Second)
			case 4:
				_ = eng.ResetUserBudgets("bob")
			case 5:
				st := eng.StatusForUser("bob", "bob_cli")
				for _, bs := range st.Budgets {
					require.GreaterOrEqual(t, bs.UsedSeconds, float64(0))
					require.GreaterOrEqual(t, bs.Utilization, float64(0))
					require.Greater(t, bs.LimitSeconds, float64(0))
				}
			case 6:
				assertBudgetClearsAtAvailableAt(t, eng, &now)
			case 7:
				enforced := op&8 != 0
				require.NoError(t, eng.SetBudgetEnforced("bob", "session", enforced))
				bs := eng.StatusForUser("bob", "bob_cli").Budgets[0]
				require.Equal(t, enforced, bs.Enforced)
				require.Equal(t, enforced && bs.UsedSeconds >= bs.LimitSeconds, bs.Exhausted)
			}
		}
	})
}

func assertBudgetClearsAtAvailableAt(t *testing.T, eng *policy.Engine, now *time.Time) {
	t.Helper()

	st := eng.StatusForUser("bob", "bob_cli")
	for _, bs := range st.Budgets {
		if !bs.Exhausted || bs.AvailableAt <= 0 {
			continue
		}
		require.GreaterOrEqual(t, bs.AvailableAt, now.Unix())
		*now = time.Unix(bs.AvailableAt, 0).UTC()
		stAfter := eng.StatusForUser("bob", "bob_cli")
		for _, after := range stAfter.Budgets {
			if after.ID == bs.ID {
				require.False(t, after.Exhausted)
			}
		}

		return
	}
}

func TestBuildBudgetReleases(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name      string
		window    time.Duration
		numMin    int
		stepMin   int
		wantExact int
	}{
		{name: "under cap", window: 5 * time.Hour, numMin: 10, stepMin: 1, wantExact: 10},
		{name: "clustered 60m", window: 7 * 24 * time.Hour, numMin: 60, stepMin: 1, wantExact: 24},
		{name: "dense 24h", window: 24 * time.Hour, numMin: 1440, stepMin: 1, wantExact: 24},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := config.Default()
			cfg.Users = map[string]config.UserConfig{
				"bob": {Name: "Bob", Role: config.RoleMember},
			}
			cfg.Clients = map[string]config.ClientConfig{
				"bob_cli": {User: "bob", Key: "sk-bob"},
			}
			cfg.Policy.Budgets = map[string]config.BudgetConfig{
				"roll": {
					Window:        tc.window,
					MaxActiveTime: 100 * time.Hour,
				},
			}

			eng, err := policy.New(cfg, "", func() time.Time { return now })
			require.NoError(t, err)

			start := now.Add(-tc.window + 5*time.Minute)
			var wantTotal float64
			for i := range tc.numMin {
				at := start.Add(time.Duration(i*tc.stepMin) * time.Minute)
				dur := time.Duration(5+i%10) * time.Second
				eng.RecordBudgetUsage("bob", at, dur)
				wantTotal += dur.Seconds()
			}

			st := eng.StatusForUser("bob", "bob_cli")
			require.Len(t, st.Budgets, 1)
			rels := st.Budgets[0].Releases
			require.NotEmpty(t, rels)
			require.LessOrEqual(t, len(rels), tc.wantExact)

			var gotTotal float64
			for i, r := range rels {
				require.Positive(t, r.Seconds)
				gotTotal += r.Seconds
				if i > 0 {
					require.Greater(t, r.At, rels[i-1].At)
				}
			}
			require.InDelta(t, wantTotal, gotTotal, 0.01)
		})
	}

	// Admission check does not allocate or need releases.
	cfg := config.Default()
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
	cfg.Users = map[string]config.UserConfig{"bob": {Name: "Bob", Role: config.RoleMember}}
	cfg.Clients = map[string]config.ClientConfig{"bob_cli": {User: "bob", Key: "sk-bob"}}
	cfg.Policy.Budgets = map[string]config.BudgetConfig{
		"roll": {Window: time.Hour, MaxActiveTime: 10 * time.Second},
	}
	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)
	eng.RecordBudgetUsage("bob", now.Add(-time.Minute), 15*time.Second)
	dec, _ := eng.Admit("bob", "bob_cli", "mac/m1", nil)
	require.False(t, dec.Allowed)
	require.Equal(t, "budget_exceeded", dec.Reason)
}

func TestSeedBudgetUsagePreservesPostResetMinuteWhenFiltered(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 30, 0, time.UTC)
	cfg := budgetTestConfig()
	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)

	require.NoError(t, eng.ResetUserBudgets("bob"))
	eng.SeedBudgetUsage([]policy.ActiveTimeBucket{
		{
			UserID:        "bob",
			Minute:        now.UnixNano() / int64(time.Minute),
			DurationNs:    int64(12 * time.Second),
			ResetFiltered: true,
		},
	})
	st := eng.StatusForUser("bob", "bob_cli")
	require.InDelta(t, 12.0, st.Budgets[0].UsedSeconds, 0.1)
}

func TestBudgetExhaustionForecast(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	cfg := config.Default()
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{"bob": {Name: "Bob", Role: config.RoleMember}}
	cfg.Clients = map[string]config.ClientConfig{"bob_cli": {User: "bob", Key: "sk-bob"}}
	cfg.Policy.Budgets = map[string]config.BudgetConfig{
		"hourly": {Window: 2 * time.Hour, MaxActiveTime: 25 * time.Minute},
	}

	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)

	// Short 2-minute burst is suppressed (< 3 active minutes).
	eng.RecordBudgetUsage("bob", now.Add(-1*time.Minute), 90*time.Second)
	eng.RecordBudgetUsage("bob", now, 90*time.Second)
	st := eng.StatusForUser("bob", "bob_cli")
	require.Zero(t, st.Budgets[0].EstimatedExhaustionAt)

	// Sustained 15-minute pace (60s/min) predicts exhaustion within 2 hours.
	for i := range 15 {
		eng.RecordBudgetUsage("bob", now.Add(-time.Duration(i)*time.Minute), time.Minute)
	}
	st = eng.StatusForUser("bob", "bob_cli")
	require.False(t, st.Budgets[0].Exhausted)
	require.Greater(t, st.Budgets[0].EstimatedExhaustionAt, now.Unix())

	// Not enforced, so there is no moment when requests stop.
	require.NoError(t, eng.SetBudgetEnforced("bob", "hourly", false))
	require.Zero(t, eng.StatusForUser("bob", "bob_cli").Budgets[0].EstimatedExhaustionAt)
	require.NoError(t, eng.SetBudgetEnforced("bob", "hourly", true))

	// Idle for 6 minutes suppresses the forecast.
	now = now.Add(6 * time.Minute)
	st = eng.StatusForUser("bob", "bob_cli")
	require.Zero(t, st.Budgets[0].EstimatedExhaustionAt)

	// Already exhausted suppresses the forecast.
	eng.RecordBudgetUsage("bob", now, 30*time.Minute)
	st = eng.StatusForUser("bob", "bob_cli")
	require.True(t, st.Budgets[0].Exhausted)
	require.Zero(t, st.Budgets[0].EstimatedExhaustionAt)
}

func TestSeedBudgetUsageBeforeClearsAndMergesOutOfOrder(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	cfg := budgetTestConfig()
	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)

	// Record initial live usage, then re-seed with zero cutoff (full reload).
	eng.RecordBudgetUsage("bob", now.Add(-2*time.Minute), 40*time.Second)

	m1 := now.Add(-10*time.Minute).UnixNano() / int64(time.Minute)
	m2 := now.Add(-5*time.Minute).UnixNano() / int64(time.Minute)
	eng.SeedBudgetUsage([]policy.ActiveTimeBucket{
		{UserID: "bob", Minute: m2, DurationNs: int64(8 * time.Second)},
		{UserID: "bob", Minute: m1, DurationNs: int64(5 * time.Second)},
		{UserID: "bob", Minute: m2, DurationNs: int64(4 * time.Second)},
	})

	st := eng.StatusForUser("bob", "bob_cli")
	require.InDelta(t, 17.0, st.Budgets[0].UsedSeconds, 0.1)
}
