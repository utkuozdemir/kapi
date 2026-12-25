package policy_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func testProvisionConfig(mode string) config.Config {
	cfg := config.Default()
	cfg.TrustedProxyListen = "127.0.0.1:8081"
	cfg.TrustedHeader = "Tailscale-User-Login"
	cfg.TrustedNameHeader = "Tailscale-User-Name"
	cfg.TrustedAutoProvision = mode
	cfg.Policy.MaxUserAPIKeys = 3
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin, Identity: "alice@example.com"},
	}

	return cfg
}

func TestResolveTrustedIdentityModesAndConcurrency(t *testing.T) {
	// Disabled mode rejects unknown identities.
	engDis, err := policy.New(testProvisionConfig(config.TrustedAutoProvisionDisabled), "", time.Now)
	require.NoError(t, err)
	_, err = engDis.ResolveTrustedIdentity("bob@example.com", "Bob")
	require.ErrorIs(t, err, policy.ErrUnknownIdentity)

	// Allow mode creates one member user with hashed ID and derived <id>_trusted client.
	stateFile := filepath.Join(t.TempDir(), "state.yaml")
	eng, err := policy.New(testProvisionConfig(config.TrustedAutoProvisionAllow), stateFile, time.Now)
	require.NoError(t, err)

	// Concurrent first-visit burst produces exactly one user.
	const workers = 12
	results := make([]policy.TrustedIdentityInfo, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func() {
			defer wg.Done()
			results[i], errs[i] = eng.ResolveTrustedIdentity("Bob.Jones@example.com", "=?UTF-8?Q?Bob_J=C3=B6nes?=")
		}()
	}
	wg.Wait()

	createdCount := 0
	var firstID string
	for i := range workers {
		require.NoError(t, errs[i])
		if results[i].Created {
			createdCount++
		}
		if i == 0 {
			firstID = results[i].UserID
		}
		require.Equal(t, firstID, results[i].UserID)
		require.Equal(t, firstID+"_trusted", results[i].ClientID)
		require.Equal(t, config.RoleMember, results[i].Role)
		require.Equal(t, "Bob Jönes", results[i].UserName)
	}
	require.Equal(t, 1, createdCount)
	require.True(t, strings.HasPrefix(firstID, "bob_jones_"))

	// Lookup finds the provisioned user without creating a new one.
	looked, ok := eng.LookupTrustedIdentity("bob.jones@EXAMPLE.COM")
	require.True(t, ok)
	require.Equal(t, firstID, looked.UserID)

	// Display-name collision with static user is disambiguated.
	alice2, err := eng.ResolveTrustedIdentity("alice@other.example", "Alice")
	require.NoError(t, err)
	require.True(t, alice2.Created)
	require.NotEqual(t, "Alice", alice2.UserName)
	require.True(t, strings.HasPrefix(alice2.UserName, "Alice ("))

	// Paused mode creates user paused indefinitely and blocks API key creation.
	pausedState := filepath.Join(t.TempDir(), "paused.yaml")
	engPaused, err := policy.New(testProvisionConfig(config.TrustedAutoProvisionPaused), pausedState, time.Now)
	require.NoError(t, err)
	carol, err := engPaused.ResolveTrustedIdentity("carol@example.com", "Carol")
	require.NoError(t, err)
	require.True(t, carol.Created)
	dec, _ := engPaused.Admit(carol.UserID, carol.ClientID, "mac/m1", nil)
	require.False(t, dec.Allowed)
	require.Equal(t, "paused", dec.Reason)
	// Verify pending-approval pause exposes Preset "indef" so admin UI shows Resume and Paused filter.
	var foundCarol bool
	for _, u := range engPaused.Snapshot().Users {
		if u.ID == carol.UserID {
			foundCarol = true
			require.Equal(t, "indef", u.PausePreset)
			require.Equal(t, "pending approval", u.PauseReason)
		}
	}
	require.True(t, foundCarol)
	_, _, err = engPaused.CreateUserAPIKey(carol.UserID, "laptop")
	require.ErrorIs(t, err, policy.ErrCallerPaused)
}

func TestResolveTrustedIdentityLimitAndRollback(t *testing.T) {
	cfg := testProvisionConfig(config.TrustedAutoProvisionAllow)
	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)

	for i := range 64 {
		info, err := eng.ResolveTrustedIdentity(fmt.Sprintf("user%d@example.com", i), fmt.Sprintf("User %d", i))
		require.NoError(t, err, "i=%d", i)
		require.True(t, info.Created)
	}
	_, err = eng.ResolveTrustedIdentity("user64@example.com", "User 64")
	require.ErrorIs(t, err, policy.ErrUserLimitReached)

	// Invalid oversized identity is rejected.
	_, err = eng.ResolveTrustedIdentity(strings.Repeat("a", 257)+"@example.com", "Long")
	require.ErrorIs(t, err, policy.ErrInvalidIdentity)

	// Unwritable state file rolls back in-memory creation.
	badPath := filepath.Join(t.TempDir(), "state.yaml")
	rbEng, err := policy.New(cfg, badPath, time.Now)
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(badPath, 0o700))
	_, err = rbEng.ResolveTrustedIdentity("dave@example.com", "Dave")
	require.Error(t, err)
	_, ok := rbEng.LookupTrustedIdentity("dave@example.com")
	require.False(t, ok)
}

func TestReconcileRuntimeUsersPromotionAndCollisions(t *testing.T) {
	// Use a kapi_-prefixed secret matching its SHA-256 digest so AuthenticateRuntimeKey actually
	// checks the runtime key index instead of exiting early on prefix check.
	// sha256("kapi_collided_secret") = 0a45764c...
	collidedSecret := "kapi_collided_secret" //nolint:gosec // synthetic test fixture key
	stateFile := filepath.Join(t.TempDir(), "state.yaml")
	raw := `
version: 1
runtime_users:
  bob_111111:
    name: "Bob Runtime"
    identity: "bob@example.com"
  alice:
    name: "Fake Alice"
    identity: "fake-alice@example.com"
  dup_ident_222222:
    name: "Dup Ident"
    identity: "alice@example.com"
  carol_333333:
    name: "Alice"
    identity: "carol@example.com"
  dan:
    name: "Dan"
runtime_clients:
  dan_key_deadbeef:
    user: dan
    name: "laptop"
    prefix: "kapi_dan"
    key_sha256: "` + fmt.Sprintf("%x", sha256.Sum256([]byte("kapi_dan_secret"))) + `"
  alice_key_deadbeef:
    user: alice
    name: "collided-key"
    prefix: "kapi_collided"
    key_sha256: "` + fmt.Sprintf("%x", sha256.Sum256([]byte(collidedSecret))) + `"
`
	require.NoError(t, os.WriteFile(stateFile, []byte(raw), 0o600))

	cfg := testProvisionConfig(config.TrustedAutoProvisionAllow)
	cfg.Users["bob_111111"] = config.UserConfig{Name: "Bob Static", Role: config.RoleAdmin, Identity: "bob@example.com"}
	cfg.Users["dan"] = config.UserConfig{Name: "Another Dan", Role: config.RoleAdmin}

	eng, err := policy.New(cfg, stateFile, time.Now)
	require.NoError(t, err)

	warnings := eng.StartupWarnings()
	require.Len(t, warnings, 5)
	require.Contains(t, strings.Join(warnings, "\n"), "alice")
	require.Contains(t, strings.Join(warnings, "\n"), "dup_ident_222222")
	require.Contains(t, strings.Join(warnings, "\n"), "alice_key_deadbeef")

	// Collided runtime user's pre-existing portal key must NOT authenticate as static admin alice.
	_, ok := eng.AuthenticateRuntimeKey([]byte(collidedSecret))
	require.False(t, ok)
	_, ok = eng.AuthenticateRuntimeKey([]byte("kapi_dan_secret"))
	require.False(t, ok, "the user in the config file can be another person")

	// New portal API keys minted later by static alice MUST still authenticate.
	_, aliceSecret, err := eng.CreateUserAPIKey("alice", "new-laptop")
	require.NoError(t, err)
	id, ok := eng.AuthenticateRuntimeKey([]byte(aliceSecret))
	require.True(t, ok)
	require.Equal(t, "alice", id.UserID)

	// Skipped non-live runtime user cannot be deleted via DeleteProvisionedUser.
	require.ErrorIs(t, eng.DeleteUser("dup_ident_222222"), policy.ErrUnknownUser)

	snap := eng.Snapshot()
	byID := make(map[string]policy.UserSnapshot, len(snap.Users))
	for _, u := range snap.Users {
		byID[u.ID] = u
	}

	// Valid promotion: static wins, not marked provisioned.
	require.Equal(t, "Bob Static", byID["bob_111111"].Name)
	require.Equal(t, config.RoleAdmin, byID["bob_111111"].Role)
	require.False(t, byID["bob_111111"].Managed)

	// Static Alice untouched.
	require.Equal(t, "Alice", byID["alice"].Name)
	require.False(t, byID["alice"].Managed)

	// Provisioned Carol merged and display name disambiguated from Alice.
	require.True(t, byID["carol_333333"].Managed)
	require.True(t, strings.HasPrefix(byID["carol_333333"].Name, "Alice ("))
}

func TestDeleteProvisionedUserCleanupAndRollback(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "state.yaml")
	cfg := testProvisionConfig(config.TrustedAutoProvisionAllow)
	cfg.Policy.Budgets = map[string]config.BudgetConfig{
		"session": {Window: time.Hour, MaxActiveTime: time.Minute, Enforce: new(false)},
	}
	eng, err := policy.New(cfg, stateFile, time.Now)
	require.NoError(t, err)

	// Static user cannot be deleted.
	require.ErrorIs(t, eng.DeleteUser("alice"), policy.ErrConfigOwned)
	require.ErrorIs(t, eng.DeleteUser("missing"), policy.ErrUnknownUser)

	bob, err := eng.ResolveTrustedIdentity("bob@example.com", "Bob")
	require.NoError(t, err)
	keySummary, secret, err := eng.CreateUserAPIKey(bob.UserID, "laptop")
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m1"})
	require.NoError(t, eng.SetUserModelAccessBatch([]policy.UserModelAccessRule{
		{User: bob.UserID, Model: "mac/m1", Access: policy.ModelAccessAllow},
	}))

	require.NoError(t, eng.SetAccessLevel("mac", bob.UserID, policy.AccessLevelHigh, 0))
	require.False(t, eng.StatusForUser(bob.UserID, bob.ClientID).Budgets[0].Enforced)
	require.NoError(t, eng.SetBudgetEnforced(bob.UserID, "session", true))
	ctx, cancel := context.WithCancel(context.Background())
	dec, lease := eng.Admit(bob.UserID, bob.ClientID, "mac/m1", cancel)
	require.True(t, dec.Allowed)

	require.NoError(t, eng.DeleteUser(bob.UserID))
	require.ErrorIs(t, ctx.Err(), context.Canceled)

	// Releasing the canceled lease preserves the captured user name instead of emitting "".
	lease.Release()
	snap := eng.Snapshot()
	for k := range snap.ActiveSecondsTotal {
		require.NotEmpty(t, k.User)
	}
	require.Empty(t, snap.Pools[0].AccessLevels)
	require.Empty(t, snap.UserModelAccess)

	// Owned runtime API key is revoked.
	_, ok := eng.AuthenticateRuntimeKey([]byte(secret))
	require.False(t, ok)
	_, ok = eng.LookupTrustedIdentity("bob@example.com")
	require.False(t, ok)
	require.NotEmpty(t, keySummary.ID)
	raw, err := os.ReadFile(stateFile)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "budget_enforced")

	// Session stats after deletion do not recreate zombie entries.
	eng.RecordSessionStats(bob.UserID, "mac/m1", time.Now(), false, 100)
	for _, u := range eng.Snapshot().Users {
		require.NotEqual(t, bob.UserID, u.ID)
	}

	// Failed save rolls back deletion.
	carol, err := eng.ResolveTrustedIdentity("carol@example.com", "Carol")
	require.NoError(t, err)
	_, carolSecret, err := eng.CreateUserAPIKey(carol.UserID, "desktop")
	require.NoError(t, err)

	require.NoError(t, eng.SetBudgetEnforced(carol.UserID, "session", true))

	require.NoError(t, os.Remove(stateFile))
	require.NoError(t, os.Mkdir(stateFile, 0o700))
	require.Error(t, eng.DeleteUser(carol.UserID))
	require.True(t, eng.StatusForUser(carol.UserID, carol.ClientID).Budgets[0].Enforced)

	_, ok = eng.LookupTrustedIdentity("carol@example.com")
	require.True(t, ok)
	_, ok = eng.AuthenticateRuntimeKey([]byte(carolSecret))
	require.True(t, ok)
}

func FuzzProvisionTrustedIdentity(f *testing.F) {
	f.Add("alice@example.com", "Alice")
	f.Add("bob.jones+tag@sub.example.com", "=?UTF-8?Q?Bob_J=C3=B6nes?=")
	f.Add("___@example.com", "")
	f.Add("bad\r\ninject@example.com", "Bad\nName")
	f.Add("very_long_prefix_abcdefghijklmnopqrstuvwxyz@example.com", strings.Repeat("x", 128))

	f.Fuzz(func(t *testing.T, ident, name string) {
		eng, err := policy.New(testProvisionConfig(config.TrustedAutoProvisionAllow), "", time.Now)
		if err != nil {
			t.Fatal(err)
		}
		info, err := eng.ResolveTrustedIdentity(ident, name)
		if err != nil {
			return
		}
		require.NotEmpty(t, info.UserID)
		require.NotEmpty(t, info.ClientID)
		require.NotEmpty(t, info.UserName)
	})
}

func renameUser(eng *policy.Engine, id, name string) (string, error) {
	err := eng.UpdateUser(id, policy.UserEdit{Name: &name})

	return eng.Config().Users[id].Name, err
}

func TestRenameUser(t *testing.T) {
	t.Parallel()

	stateFile := filepath.Join(t.TempDir(), "state.yaml")
	eng, err := policy.New(testProvisionConfig(config.TrustedAutoProvisionAllow), stateFile, time.Now)
	require.NoError(t, err)

	bob, err := eng.ResolveTrustedIdentity("bob@example.com", "Robert Smith")
	require.NoError(t, err)
	_, secret, err := eng.CreateUserAPIKey(bob.UserID, "laptop")
	require.NoError(t, err)

	// Static and unknown users are rejected.
	_, err = renameUser(eng, "alice", "Alicia")
	require.ErrorIs(t, err, policy.ErrConfigOwned)
	_, err = renameUser(eng, "missing", "Ghost")
	require.ErrorIs(t, err, policy.ErrUnknownUser)

	// Empty or control-only names are rejected.
	_, err = renameUser(eng, bob.UserID, "  \n\t ")
	require.ErrorIs(t, err, policy.ErrInvalidDisplayName)

	// Case-insensitive collision with another user is rejected.
	_, err = renameUser(eng, bob.UserID, "alice")
	require.ErrorIs(t, err, policy.ErrDisplayNameTaken)

	// Valid rename updates portal API key index and persists across engine reload.
	got, err := renameUser(eng, bob.UserID, "Bob")
	require.NoError(t, err)
	require.Equal(t, "Bob", got)

	keyInfo, ok := eng.AuthenticateRuntimeKey([]byte(secret))
	require.True(t, ok)
	require.Equal(t, "Bob", keyInfo.UserName)

	// Re-applying the same name is a no-op.
	got, err = renameUser(eng, bob.UserID, "Bob")
	require.NoError(t, err)
	require.Equal(t, "Bob", got)

	eng2, err := policy.New(testProvisionConfig(config.TrustedAutoProvisionAllow), stateFile, time.Now)
	require.NoError(t, err)
	info, ok := eng2.LookupTrustedIdentity("bob@example.com")
	require.True(t, ok)
	require.Equal(t, "Bob", info.UserName)
}

func FuzzRenameUser(f *testing.F) {
	f.Add("Bob")
	f.Add("  \n\t ")
	f.Add("alice")
	f.Add("Bad\r\nName")
	f.Add(strings.Repeat("x", 128))

	f.Fuzz(func(t *testing.T, rawName string) {
		eng, err := policy.New(testProvisionConfig(config.TrustedAutoProvisionAllow), "", time.Now)
		if err != nil {
			t.Fatal(err)
		}
		bob, err := eng.ResolveTrustedIdentity("bob@example.com", "Robert")
		if err != nil {
			t.Fatal(err)
		}
		got, err := renameUser(eng, bob.UserID, rawName)
		if err != nil {
			return
		}
		require.NotEmpty(t, got)
	})
}
