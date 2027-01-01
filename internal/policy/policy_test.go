package policy_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func testConfig() config.Config {
	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
		"carol": {Name: "Carol", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli":   {User: "alice", Key: "k-alice-cli"},
		"alice_webui": {User: "alice", Key: "k-alice-web"},
		"bob_cli":     {User: "bob", Key: "k-bob"},
		"carol_cli":   {User: "carol", Key: "k-carol"},
	}

	return cfg
}

func TestPolicyPrecedence(t *testing.T) {
	now := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
	eng, err := policy.New(testConfig(), "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1", "mac/m2"})
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))

	requireDenied := func(user, model string, status int, reason string) {
		t.Helper()
		dec, lease := eng.Admit(user, user+"_cli", model, nil)
		require.False(t, dec.Allowed)
		require.Nil(t, lease)
		require.Equal(t, status, dec.HTTPStatus)
		require.Equal(t, reason, dec.Reason)
	}

	requireDenied("bob", "mac/m2", http.StatusNotFound, "model_not_found")
	requireDenied("bob", "", http.StatusNotFound, "model_not_found")
	require.NoError(t, eng.SetUserPause("bob", 0, "indef"))
	requireDenied("bob", "mac/m2", http.StatusServiceUnavailable, "paused")
	require.NoError(t, eng.SetAccessLevel("mac", "alice", policy.AccessLevelExclusive, 0))
	requireDenied("bob", "mac/m2", http.StatusServiceUnavailable, "exclusive")
	require.NoError(t, eng.SetMaintenance(true, ""))
	requireDenied("bob", "mac/m2", http.StatusServiceUnavailable, "maintenance")
	requireDenied("alice", "mac/m1", http.StatusServiceUnavailable, "maintenance")
}

func TestCancelKeepsRequestsOfUserWithRaisedAccess(t *testing.T) {
	eng, err := policy.New(testConfig(), "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))
	require.NoError(t, eng.SetAccessLevel("mac", "alice", policy.AccessLevelHigh, 0))

	carolCtx, carolCancel := context.WithCancel(t.Context())
	_, carolLease := eng.Admit("carol", "carol_cli", "mac/m1", carolCancel)
	defer carolLease.Release()
	aliceCtx, aliceCancel := context.WithCancel(t.Context())
	_, aliceLease := eng.Admit("alice", "alice_cli", "mac/m1", aliceCancel)
	defer aliceLease.Release()

	require.Equal(t, 1, eng.CancelRunningRequests())
	require.Error(t, carolCtx.Err())
	require.NoError(t, aliceCtx.Err())

	require.NoError(t, eng.SetMaintenance(true, ""))
	eng.CancelRunningRequests()
	require.Error(t, aliceCtx.Err())
}

func applyFuzzPolicyAction(
	t *testing.T, eng *policy.Engine, op byte, held *[]*policy.Lease,
) {
	t.Helper()
	dur := time.Duration(int(op)*60) * time.Second
	switch op % 18 {
	case 0:
		_ = eng.SetAccessLevel("mac", "bob", policy.AccessLevelHigh, dur)
	case 1:
		_ = eng.SetAccessLevel("mac", "bob", policy.AccessLevelLow, 0)
	case 2:
		_ = eng.SetUserPauseWithReason("bob", dur, "2h", "pause note")
	case 3:
		_ = eng.SetModelMemberEnabled("mac/m1", op%2 == 0)
	case 4:
		dec, lease := eng.Admit("bob", "bob_cli", "mac/m1", nil)
		if dec.Allowed {
			*held = append(*held, lease)
		} else if dec.RetryAfterSeconds > 0 {
			require.Less(t, dec.RetryAfterSeconds, 60)
		}
	case 5:
		if len(*held) > 0 {
			(*held)[0].Release()
			*held = (*held)[1:]
		}
	case 6:
		dec, lease := eng.Admit("alice", "alice_cli", "mac/m1", nil)
		if dec.Allowed {
			*held = append(*held, lease)
		}
	case 7:
		_ = eng.SetAccessLevel("mac", "alice", policy.AccessLevelExclusive, dur)
	case 8:
		_ = eng.StatusForUser("bob", "bob_cli")
	case 9:
		_ = eng.SetMaintenance(op%2 == 0, "restarting")
	case 10:
		_ = eng.SetUserPauseWithReason("alice", dur, "2h", "admin self-pause")
	case 11:
		_ = eng.SetPoolCapacity("mac", int(op/18), new(dur))
	case 12:
		_ = eng.CancelRunningRequests()
	case 13:
		modes := []policy.ModelAccess{
			policy.ModelAccessInherit,
			policy.ModelAccessAllow,
			policy.ModelAccessDeny,
		}
		user := "bob"
		if op%2 == 0 {
			user = "alice"
		}
		_ = eng.SetUserModelAccessBatch([]policy.UserModelAccessRule{
			{User: user, Model: "mac/m1", Access: modes[int(op)%len(modes)]},
		})
	case 14:
		_ = eng.SetModelMemberEnabledWithOptions("mac/m1", op%2 == 0, op%3 == 0)
	case 15:
		eng.UpdateDiscoveredModelsWithMeta([]policy.DiscoveredModel{
			{ID: "mac/m1", Kind: "chat"},
		})
	case 16:
		eng.RecordUpstreamHealth("mac", op%2 == 0, 1, "")
	case 17:
		_ = eng.StatusForUser("alice", "alice_cli")
	}
}

func FuzzPolicyActions(f *testing.F) {
	f.Add([]byte{4, 4, 4, 4, 9, 4, 10, 4})
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10})
	f.Add([]byte{4, 0, 4, 12, 13, 27, 9, 12})
	f.Add([]byte{6, 17, 4, 35, 4, 53, 5, 71})

	f.Fuzz(func(t *testing.T, ops []byte) {
		now := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
		cfg := testConfig()
		cfg.Pools = map[string]config.PoolConfig{"mac": {MaxConcurrentRequests: 3}}
		eng, err := policy.New(cfg, "", func() time.Time { return now })
		require.NoError(t, err)
		eng.UpdateDiscoveredModels([]string{"mac/m1"})
		require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))

		var held []*policy.Lease
		defer func() {
			for _, l := range held {
				l.Release()
			}
		}()

		for i, op := range ops {
			if i >= 32 {
				break
			}

			applyFuzzPolicyAction(t, eng, op, &held)

			// Core invariants checked on every step.
			require.True(t, eng.IsModelAllowedForUser("alice", "mac/m1"))
			bobAllowed := eng.IsModelAllowedForUser("bob", "mac/m1")
			bobSt := eng.StatusForUser("bob", "bob_cli")
			require.Equal(t, bobAllowed, slices.Contains(bobSt.Models, "mac/m1"))
		}

		snap := eng.Snapshot()
		for i := 1; i < len(snap.UserModelAccess); i++ {
			prev, cur := snap.UserModelAccess[i-1], snap.UserModelAccess[i]
			require.LessOrEqual(t, prev.User+"\x00"+prev.Model, cur.User+"\x00"+cur.Model)
		}
	})
}

func TestStatusForUserDuringExclusiveAccess(t *testing.T) {
	now := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	eng, err := policy.New(testConfig(), "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))
	require.NoError(t, eng.SetAccessLevel("mac", "alice", policy.AccessLevelExclusive, 0))

	status := eng.StatusForUser("bob", "bob_cli")
	bob := status.Pools[0]
	require.False(t, bob.Available)
	require.Equal(t, "exclusive_by_other", bob.Status)
	require.Empty(t, bob.Holder, "members must not see who has exclusive access")
	require.NotNil(t, bob.AvailableAt)
	require.Equal(t, []string{"mac/m1"}, status.Models)

	alice := eng.StatusForUser("alice", "alice_cli").Pools[0]
	require.True(t, alice.Available)
	require.Equal(t, "exclusive", alice.Status)

	require.NoError(t, eng.SetAccessLevel("mac", "alice", policy.AccessLevelHigh, 0))
	require.Equal(t, "high", eng.StatusForUser("alice", "alice_cli").Pools[0].Status)
	require.Equal(t, "available", eng.StatusForUser("bob", "bob_cli").Pools[0].Status)

	require.NoError(t, eng.SetAccessLevel("mac", "bob", policy.AccessLevelExclusive, 0))
	require.Equal(t, "Bob", eng.StatusForUser("alice", "alice_cli").Pools[0].Holder)
}

func TestAccessLevelSaveFailure(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.yaml")
	eng, err := policy.New(testConfig(), statePath, time.Now)
	require.NoError(t, err)
	require.NoError(t, eng.SetAccessLevel("mac", "alice", policy.AccessLevelHigh, 0))

	// The atomic rename fails when the path is a directory.
	require.NoError(t, os.Remove(statePath))
	require.NoError(t, os.Mkdir(statePath, 0o700))
	require.Error(t, eng.SetAccessLevel("mac", "alice", policy.AccessLevelNormal, 0))
	require.Error(t, eng.SetAccessLevel("mac", "bob", policy.AccessLevelExclusive, 0))
	require.Equal(t, "alice", eng.Snapshot().Pools[0].AccessLevels[0].UserID)
	require.Error(t, eng.SetUserPause("alice", 0, "indef"))
	require.Equal(t, "alice", eng.Snapshot().Pools[0].AccessLevels[0].UserID)
}

func TestMaintenancePersistence(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "state.yaml")
	eng, err := policy.New(testConfig(), stateFile, time.Now)
	require.NoError(t, err)
	require.NoError(t, eng.SetMaintenance(true, "restarting oMLX"))

	reloaded, err := policy.New(testConfig(), stateFile, time.Now)
	require.NoError(t, err)
	snap := reloaded.Snapshot()
	require.True(t, snap.Maintenance)
	require.Equal(t, "restarting oMLX", snap.MaintenanceReason)
	for _, access := range snap.PoolUserAccess["mac"] {
		require.Equal(t, int64(-1), access.AvailableAt, "maintenance must report indefinite unavailability")
	}
}

func TestRecordSessionStats(t *testing.T) {
	now := time.Date(2026, 12, 14, 15, 30, 0, 0, time.UTC)
	cfg := testConfig()

	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)

	eng.RecordSessionStats("alice", "mac/m1", now, false, 150)
	eng.RecordSessionStats("alice", "mac/m1", now.Add(time.Second), true, 0)

	snap := eng.Snapshot()
	require.Equal(t, now, snap.ModelLastUsed["mac/m1"])
	var found bool
	for _, u := range snap.Users {
		if u.ID == "alice" {
			found = true
			require.Equal(t, int64(1), u.SessionRequests)
			require.Equal(t, int64(150), u.SessionTokens)
			require.Equal(t, now.Add(time.Second), u.LastActive)
		}
	}
	require.True(t, found)
}

func TestStatusForUserIncludesModelInfoForAllowedModelsOnly(t *testing.T) {
	now := time.Date(2026, 12, 14, 15, 45, 0, 0, time.UTC)
	overall := 84
	cfg := testConfig()
	cfg.Models = map[string]config.ModelConfig{
		"mac/m1": {
			URL:    "https://example.com/m1",
			Tags:   []string{"fast"},
			Scores: config.ModelScores{Overall: &overall},
		},
		"mac/m2": {URL: "https://example.com/m2", Tags: []string{"admin-only"}},
	}

	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1", "mac/m2"})
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))

	bobSt := eng.StatusForUser("bob", "bob_cli")
	require.Equal(t, []string{"mac/m1"}, bobSt.Models)
	require.Contains(t, bobSt.ModelInfo, "mac/m1")
	require.NotContains(t, bobSt.ModelInfo, "mac/m2")
	require.Equal(t, 84, *bobSt.ModelInfo["mac/m1"].Scores.Overall)

	aliceSt := eng.StatusForUser("alice", "alice_cli")
	require.Contains(t, aliceSt.ModelInfo, "mac/m1")
	require.Contains(t, aliceSt.ModelInfo, "mac/m2")
}

func TestConcurrencyCapAndRetryAfterPacing(t *testing.T) {
	now := time.Date(2026, 12, 15, 18, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Pools = map[string]config.PoolConfig{"mac": {MaxConcurrentRequests: 2}}

	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))

	// Bob takes both slots.
	dec1, l1 := eng.Admit("bob", "bob_cli", "mac/m1", nil)
	require.True(t, dec1.Allowed)
	require.Equal(t, 2, dec1.ConcurrencyLimit)
	require.Equal(t, 1, dec1.ConcurrencyAvailable)

	dec2, l2 := eng.Admit("bob", "bob_cli", "mac/m1", nil)
	require.True(t, dec2.Allowed)
	require.Equal(t, 2, dec2.ConcurrencyLimit)
	require.Equal(t, 0, dec2.ConcurrencyAvailable)

	// StatusForUser reports concurrency capacity when enabled.
	st := eng.StatusForUser("bob", "bob_cli").Pools[0]
	require.Equal(t, 2, st.MaxConcurrentRequests)
	require.NotNil(t, st.ActiveRequests)
	require.Equal(t, 2, *st.ActiveRequests)

	// Admins do not get ahead of others.
	decAdmin, lAdmin := eng.Admit("alice", "alice_cli", "mac/m1", nil)
	require.False(t, decAdmin.Allowed)
	require.Nil(t, lAdmin)
	require.Equal(t, http.StatusServiceUnavailable, decAdmin.HTTPStatus)
	require.Equal(t, "pool_busy", decAdmin.Reason)
	require.GreaterOrEqual(t, decAdmin.RetryAfterSeconds, 3)
	require.LessOrEqual(t, decAdmin.RetryAfterSeconds, 15)
	require.Equal(t, 2, decAdmin.ConcurrencyLimit)
	require.Equal(t, 0, decAdmin.ConcurrencyAvailable)

	// Consecutive capacity rejections stay within [3, 15] seconds.
	for range 10 {
		d, _ := eng.Admit("alice", "alice_cli", "mac/m1", nil)
		require.False(t, d.Allowed)
		require.GreaterOrEqual(t, d.RetryAfterSeconds, 3)
		require.LessOrEqual(t, d.RetryAfterSeconds, 15)
	}

	// Exempt requests (e.g. /v1/embeddings) bypass the concurrency cap and omit RateLimit headers.
	decEmb, lEmb := eng.AdmitWithOptions("bob", "bob_cli", "mac/m1", nil, policy.AdmitOptions{ExemptConcurrency: true})
	require.True(t, decEmb.Allowed)
	require.Equal(t, 0, decEmb.ConcurrencyLimit)
	lEmb.Release()

	// Releasing a slot admits the next request, and idle status still reports ActiveRequests=0.
	l1.Release()
	dec3, l3 := eng.Admit("bob", "bob_cli", "mac/m1", nil)
	require.True(t, dec3.Allowed)
	require.Equal(t, 0, dec3.ConcurrencyAvailable)
	l2.Release()
	l3.Release()

	stZero := eng.StatusForUser("bob", "bob_cli").Pools[0]
	require.NotNil(t, stZero.ActiveRequests)
	require.Equal(t, 0, *stZero.ActiveRequests)
}

func TestAdminPause(t *testing.T) {
	eng, err := policy.New(testConfig(), "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})

	require.NoError(t, eng.SetUserPause("alice", 2*time.Hour, "2h"))
	dec, _ := eng.Admit("alice", "alice_cli", "mac/m1", nil)
	require.False(t, dec.Allowed)
	require.Equal(t, http.StatusServiceUnavailable, dec.HTTPStatus)
	require.Equal(t, "paused", dec.Reason)

	require.NoError(t, eng.SetUserPause("alice", 0, "indef"))
	status := eng.StatusForUser("alice", "alice_cli").Pools[0]
	require.Equal(t, "paused", status.Status)
	require.True(t, status.Indefinite)

	require.NoError(t, eng.SetUserPause("alice", 0, "off"))
	dec, lease := eng.Admit("alice", "alice_cli", "mac/m1", nil)
	require.True(t, dec.Allowed)
	lease.Release()
}

func TestUserModelAccessPrecedenceAndPersistence(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	statePath := filepath.Join(t.TempDir(), "state.yaml")

	cfg := testConfig()
	cfg.Policy.DefaultMemberAccess = config.MemberAccessDeny
	eng, err := policy.New(cfg, statePath, func() time.Time { return now })
	require.NoError(t, err)

	eng.UpdateDiscoveredModels([]string{"mac/m_open", "mac/m_closed", "mac/m_stale"})
	require.NoError(t, eng.SetModelMemberEnabled("mac/m_open", true))
	require.NoError(t, eng.SetModelMemberEnabled("mac/m_closed", false))

	// Override: allow bob on m_closed, deny bob on m_open, and try to deny admin (admin remains exempt).
	err = eng.SetUserModelAccessBatch([]policy.UserModelAccessRule{
		{User: "bob", Model: "mac/m_closed", Access: policy.ModelAccessAllow},
		{User: "bob", Model: "mac/m_open", Access: policy.ModelAccessDeny},
		{User: "bob", Model: "mac/m_stale", Access: policy.ModelAccessAllow},
		{User: "alice", Model: "mac/m_closed", Access: policy.ModelAccessDeny},
	})
	require.NoError(t, err)

	// Shared evaluation across IsModelAllowedForUser, StatusForUser, and AdmitWithOptions.
	require.True(t, eng.IsModelAllowedForUser("alice", "mac/m_closed"))
	require.True(t, eng.IsModelAllowedForUser("bob", "mac/m_closed"))
	require.False(t, eng.IsModelAllowedForUser("bob", "mac/m_open"))
	require.True(t, eng.IsModelAllowedForUser("carol", "mac/m_open"))
	require.False(t, eng.IsModelAllowedForUser("carol", "mac/m_closed"))

	bobStatus := eng.StatusForUser("bob", "bob_cli")
	require.Contains(t, bobStatus.Models, "mac/m_closed")
	require.NotContains(t, bobStatus.Models, "mac/m_open")

	dec, lease := eng.Admit("bob", "bob_cli", "mac/m_open", func() {})
	require.False(t, dec.Allowed)
	require.Equal(t, "model_not_found", dec.Reason)
	require.Nil(t, lease)

	dec, lease = eng.Admit("bob", "bob_cli", "mac/m_closed", func() {})
	require.True(t, dec.Allowed)
	lease.Release()

	// Unknown user in a batch rejects atomically without changing state.
	err = eng.SetUserModelAccessBatch([]policy.UserModelAccessRule{
		{User: "carol", Model: "mac/m_closed", Access: policy.ModelAccessAllow},
		{User: "ghost", Model: "mac/m_closed", Access: policy.ModelAccessAllow},
	})
	require.ErrorIs(t, err, policy.ErrUnknownUser)
	require.False(t, eng.IsModelAllowedForUser("carol", "mac/m_closed"))

	// Pruning a stale model also clears its per-user overrides.
	eng.UpdateDiscoveredModels([]string{"mac/m_open", "mac/m_closed"})
	require.NoError(t, eng.PruneModel("mac/m_stale"))
	for _, r := range eng.Snapshot().UserModelAccess {
		require.NotEqual(t, "mac/m_stale", r.Model)
	}

	// Reloading from state.yaml preserves overrides.
	reloaded, err := policy.New(cfg, statePath, func() time.Time { return now })
	require.NoError(t, err)
	reloaded.UpdateDiscoveredModels([]string{"mac/m_open", "mac/m_closed"})
	require.True(t, reloaded.IsModelAllowedForUser("bob", "mac/m_closed"))
	require.False(t, reloaded.IsModelAllowedForUser("bob", "mac/m_open"))

	// Global change preserves overrides when clearOverrides is false, clears when true.
	require.NoError(t, reloaded.SetModelMemberEnabledWithOptions("mac/m_closed", false, false))
	require.True(t, reloaded.IsModelAllowedForUser("bob", "mac/m_closed"))
	require.NoError(t, reloaded.SetModelMemberEnabledWithOptions("mac/m_closed", false, true))
	require.False(t, reloaded.IsModelAllowedForUser("bob", "mac/m_closed"))
}

// Models follow default_member_access until an admin decides, also after a restart with another default.
func TestDefaultMemberAccessIsNotSaved(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.yaml")
	load := func(access config.MemberAccess) *policy.Engine {
		cfg := testConfig()
		cfg.Policy.DefaultMemberAccess = access
		eng, err := policy.New(cfg, statePath, time.Now)
		require.NoError(t, err)
		eng.RecordUpstreamHealth("mac", true, 1, "")
		eng.UpdateDiscoveredModels([]string{"mac/decided", "mac/new"})

		return eng
	}

	eng := load(config.MemberAccessDeny)
	require.NoFileExists(t, statePath, "finding models is not a decision of an admin")
	require.NoError(t, eng.SetModelMemberEnabled("mac/decided", false))

	eng = load(config.MemberAccessAllow)
	require.True(t, eng.IsModelAllowedForUser("bob", "mac/new"))
	require.False(t, eng.IsModelAllowedForUser("bob", "mac/decided"))
	require.True(t, eng.Snapshot().ModelMemberEnabled["mac/new"])

	// A model which is gone is stale only when an admin has decided something about it.
	require.NoError(t, eng.SetUserModelAccessBatch([]policy.UserModelAccessRule{
		{User: "bob", Model: "mac/new", Access: policy.ModelAccessDeny},
	}))
	eng.UpdateDiscoveredModels([]string{"mac/other"})
	require.Equal(t, []string{"mac/decided", "mac/new"}, eng.Snapshot().StaleModels)
	require.NoError(t, eng.PruneModel("mac/new"))
	require.ErrorIs(t, eng.PruneModel("mac/new"), policy.ErrUnknownModel)
	eng.UpdateDiscoveredModels(nil)
	require.Equal(t, []string{"mac/decided"}, eng.Snapshot().StaleModels)
}

func TestModelMemberChangedAtPersistence(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	statePath := t.TempDir() + "/state.yaml"

	cfg := testConfig()
	eng, err := policy.New(cfg, statePath, func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})

	// First toggle (default deny -> allow) records the change timestamp.
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))
	require.Equal(t, now, eng.Snapshot().ModelMemberChangedAt["mac/m1"])

	// Re-applying the same state leaves the timestamp unchanged.
	later := now.Add(time.Hour)
	now = later
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))
	require.Equal(t, time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC), eng.Snapshot().ModelMemberChangedAt["mac/m1"])

	// Toggling back to deny updates the timestamp.
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", false))
	require.Equal(t, later, eng.Snapshot().ModelMemberChangedAt["mac/m1"])

	// Persists across engine reload.
	reloaded, err := policy.New(cfg, statePath, func() time.Time { return later })
	require.NoError(t, err)
	reloaded.UpdateDiscoveredModels([]string{"mac/m1"})
	require.Equal(t, later, reloaded.Snapshot().ModelMemberChangedAt["mac/m1"])

	// Failed save rolls back the timestamp.
	require.NoError(t, os.Remove(statePath))
	require.NoError(t, os.Mkdir(statePath, 0o700))
	now = later.Add(time.Hour)
	require.Error(t, reloaded.SetModelMemberEnabled("mac/m1", true))
	require.Equal(t, later, reloaded.Snapshot().ModelMemberChangedAt["mac/m1"])
}

func TestStateFileVersion(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "state.yaml")
	write := func(content string) {
		t.Helper()
		require.NoError(t, os.WriteFile(stateFile, []byte(content), 0o600))
	}

	for _, content := range []string{"user_pauses:\n  carol:\n    preset: indef\n", "version: 2\n"} {
		write(content)
		_, err := policy.New(testConfig(), stateFile, time.Now)
		require.ErrorContains(t, err, "group_capacity_overrides, access_levels, model_member_enabled")
	}

	write("version: 1\nuser_pauses:\n  carol:\n    preset: indef\n")
	eng, err := policy.New(testConfig(), stateFile, time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})
	require.NoError(t, eng.SetModelMemberEnabled("mac/m1", true))
	require.Equal(t, "paused", eng.StatusForUser("carol", "carol_cli").Pools[0].Status)

	write("")
	eng, err = policy.New(testConfig(), stateFile, time.Now)
	require.NoError(t, err, "an empty file is a new start")
	require.NotEmpty(t, eng.StartupWarnings(), "empty state.yaml should emit a startup warning")
	require.NoError(t, eng.SetMaintenance(true, ""))
	raw, err := os.ReadFile(stateFile)
	require.NoError(t, err)
	require.Contains(t, string(raw), "version: 1\n")
}
