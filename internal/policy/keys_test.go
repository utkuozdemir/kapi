package policy_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func testKeyConfig(maxKeys int) config.Config {
	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
	cfg.Policy.MaxUserAPIKeys = maxKeys
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleMember, Identity: "alice@example.com"},
		"bob":   {Name: "Bob", Role: config.RoleMember, Identity: "bob@example.com"},
	}

	return cfg
}

func TestRuntimeAPIKeysLifecycle(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state.yaml")
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	eng, err := policy.New(testKeyConfig(0), stateFile, func() time.Time { return now })
	require.NoError(t, err)

	// Disabled when max_user_api_keys == 0.
	_, _, err = eng.CreateUserAPIKey("alice", "laptop")
	require.ErrorIs(t, err, policy.ErrAPIKeysDisabled)

	eng, err = policy.New(testKeyConfig(2), stateFile, func() time.Time { return now })
	require.NoError(t, err)

	_, _, err = eng.CreateUserAPIKey("alice", "   ")
	require.ErrorIs(t, err, policy.ErrInvalidAPIKeyName)
	_, _, err = eng.CreateUserAPIKey("alice", strings.Repeat("a", 65))
	require.ErrorIs(t, err, policy.ErrInvalidAPIKeyName)

	cl1, secret1, err := eng.CreateUserAPIKey("alice", "laptop")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(secret1, "kapi_"))
	require.NotNil(t, cl1.Key)
	require.Len(t, cl1.Key.Prefix, 13)
	require.Equal(t, secret1[:13], cl1.Key.Prefix)

	// Lock-free lookup succeeds for valid secret and rejects bad/non-prefixed keys.
	id, ok := eng.AuthenticateRuntimeKey([]byte(secret1))
	require.True(t, ok)
	require.Equal(t, cl1.ID, id.ClientID)
	require.Equal(t, "alice", id.UserID)
	_, ok = eng.AuthenticateRuntimeKey([]byte("bad-key"))
	require.False(t, ok)
	_, ok = eng.AuthenticateRuntimeKey([]byte("kapi_wrong"))
	require.False(t, ok)

	// Plaintext secret must never be written to state.yaml.
	rawState, err := os.ReadFile(stateFile)
	require.NoError(t, err)
	require.NotContains(t, string(rawState), secret1)

	// Cap enforced per user.
	cl2, _, err := eng.CreateUserAPIKey("alice", "desktop")
	require.NoError(t, err)
	_, _, err = eng.CreateUserAPIKey("alice", "third")
	require.ErrorIs(t, err, policy.ErrAPIKeyLimitReached)

	// Bob still gets his own quota.
	_, _, err = eng.CreateUserAPIKey("bob", "laptop")
	require.NoError(t, err)

	// Admission succeeds for runtime client and maps Prometheus label to _portal.
	eng.UpdateDiscoveredModels([]string{"mac/m1"})
	canceled := false
	dec, lease := eng.Admit("alice", cl1.ID, "mac/m1", func() { canceled = true })
	require.True(t, dec.Allowed)
	require.NotNil(t, lease)

	snap := eng.Snapshot()
	require.Equal(
		t,
		1,
		snap.ActiveRequests[policy.ActiveKey{User: "alice", Client: policy.PortalMetricsClientLabel, Model: "mac/m1"}],
	)
	require.Equal(t, cl1.ID, snap.ActiveRequestList[0].ClientID)

	// Wrong owner cannot revoke Alice's key.
	require.ErrorIs(t, eng.RevokeAPIKey(cl1.ID, "bob"), policy.ErrUnknownAPIKey)

	// Revoking cancels active request and removes key from index immediately.
	require.NoError(t, eng.RevokeAPIKey(cl1.ID, "alice"))
	require.True(t, canceled)
	_, ok = eng.AuthenticateRuntimeKey([]byte(secret1))
	require.False(t, ok)
	lease.Release()

	// Revoke persisted across reload; cl2 still works.
	reloaded, err := policy.New(testKeyConfig(2), stateFile, func() time.Time { return now })
	require.NoError(t, err)
	snap = reloaded.Snapshot()
	var foundCl1, foundCl2 bool
	for _, u := range snap.Users {
		if u.ID == "alice" {
			for _, c := range u.Clients {
				if c.ID == cl1.ID {
					foundCl1 = true
				}
				if c.ID == cl2.ID {
					foundCl2 = true
				}
			}
		}
	}
	require.False(t, foundCl1)
	require.True(t, foundCl2)

	// Reconcile removes orphaned keys (removed user), static ID collisions, and bad hashes.
	badState := `version: 1
runtime_clients:
  ghost_key_00000001:
    user: deleted_user
    name: ghost
    prefix: kapi_12345678
    key_sha256: ` + strings.Repeat("a", 64) + `
  alice_trusted:
    user: alice
    name: collide
    prefix: kapi_12345678
    key_sha256: ` + strings.Repeat("b", 64) + `
  alice_key_badhash:
    user: alice
    name: bad
    prefix: kapi_12345678
    key_sha256: not-hex
`
	orphanFile := filepath.Join(dir, "orphan.yaml")
	require.NoError(t, os.WriteFile(orphanFile, []byte(badState), 0o600))
	reconciled, err := policy.New(testKeyConfig(2), orphanFile, func() time.Time { return now })
	require.NoError(t, err)
	require.Len(t, reconciled.StartupWarnings(), 3)

	// Save failure rolls back create and revoke.
	rbDir := t.TempDir()
	rbFile := filepath.Join(rbDir, "state.yaml")
	rbEng, err := policy.New(testKeyConfig(2), rbFile, func() time.Time { return now })
	require.NoError(t, err)
	rbCl, rbSecret, err := rbEng.CreateUserAPIKey("alice", "persist")
	require.NoError(t, err)
	// Replace parent directory permissions so os.CreateTemp fails.
	require.NoError(t, os.Chmod(rbDir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(rbDir, 0o700) })

	if os.Geteuid() != 0 {
		_, _, err = rbEng.CreateUserAPIKey("alice", "should_fail")
		require.Error(t, err)
		err = rbEng.RevokeAPIKey(rbCl.ID, "alice")
		require.Error(t, err)
		// Key remains authenticated after failed revoke.
		_, ok = rbEng.AuthenticateRuntimeKey([]byte(rbSecret))
		require.True(t, ok)
	}
}

func FuzzLoadRuntimeClients(f *testing.F) {
	f.Add(
		[]byte(
			"runtime_clients:\n  alice_key_1234abcd:\n    user: alice\n    name: laptop\n    prefix: kapi_12345678\n    key_sha256: " + strings.Repeat(
				"0",
				64,
			) + "\n",
		),
	)
	f.Add([]byte("runtime_clients:\n  BAD-ID:\n    user: alice\n    key_sha256: xyz\n"))
	f.Add([]byte("runtime_users:\n  bob_123456:\n    name: Bob\n    identity: bob@example.com\n"))
	f.Add([]byte("runtime_users:\n  alice:\n    name: Alice\n    identity: alice@other.example\n"))
	f.Add([]byte("invalid: [yaml"))

	f.Fuzz(func(t *testing.T, data []byte) {
		stateFile := filepath.Join(t.TempDir(), "state.yaml")
		if err := os.WriteFile(stateFile, data, 0o600); err != nil {
			return
		}
		eng, err := policy.New(testKeyConfig(5), stateFile, time.Now)
		if err != nil {
			return
		}
		_, _ = eng.AuthenticateRuntimeKey([]byte("kapi_fuzz"))
		snap := eng.Snapshot()
		for _, u := range snap.Users {
			for _, c := range u.Clients {
				require.NotEmpty(t, c.ID)
			}
		}
	})
}
