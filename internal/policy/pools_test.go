package policy_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func multiPoolConfig() config.Config {
	return config.Config{
		Pools: map[string]config.PoolConfig{
			"host_a": {Name: "Host A", MaxConcurrentRequests: 2},
			"host_b": {Name: "Host B", MaxConcurrentRequests: 1},
		},
		Upstreams: map[string]config.UpstreamConfig{
			"a_llm": {Name: "A LLM", URL: "http://127.0.0.1:8001", Pool: "host_a"},
			"b_llm": {Name: "B LLM", URL: "http://127.0.0.1:8002", Pool: "host_b"},
		},
		Policy: config.PolicyConfig{
			DefaultMemberAccess: config.MemberAccessAllow,
		},
		Users: map[string]config.UserConfig{
			"alice": {Name: "Alice", Role: config.RoleAdmin},
			"bob":   {Name: "Bob", Role: config.RoleMember},
		},
		Clients: map[string]config.ClientConfig{
			"alice_cli": {User: "alice", Key: "k1"},
			"bob_cli":   {User: "bob", Key: "k2"},
		},
	}
}

func TestMultiPoolAccessLevelIsolation(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	eng, err := policy.New(multiPoolConfig(), "", func() time.Time { return now })
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	eng.UpdateDiscoveredModels([]string{"a_llm/model-a", "b_llm/model-b", "a_llm/embed-a"})

	if err = eng.SetAccessLevel(
		"nope",
		"alice",
		policy.AccessLevelNormal,
		0,
	); !errors.Is(
		err,
		policy.ErrPoolNotFound,
	) {
		t.Fatalf("expected ErrPoolNotFound, got %v", err)
	}
	if err = eng.ValidatePool("nope"); !errors.Is(err, policy.ErrPoolNotFound) {
		t.Fatalf("expected ValidatePool ErrPoolNotFound, got %v", err)
	}
	if err = eng.ValidatePool("host_a"); err != nil {
		t.Fatalf("expected ValidatePool nil, got %v", err)
	}

	// Alice has exclusive access to host_a, so bob can only use host_b.
	if err = eng.SetAccessLevel("host_a", "alice", policy.AccessLevelExclusive, 0); err != nil {
		t.Fatalf("SetAccessLevel: %v", err)
	}
	dec, _ := eng.Admit("bob", "bob_cli", "a_llm/model-a", nil)
	if dec.Allowed || dec.Reason != "exclusive" {
		t.Fatalf("expected bob denied on host_a, got %+v", dec)
	}
	dec, lease := eng.Admit("bob", "bob_cli", "b_llm/model-b", nil)
	if !dec.Allowed {
		t.Fatalf("expected bob allowed on host_b, got %+v", dec)
	}
	lease.Release()

	// Embeddings still count in TotalActiveInFlight even though exempt from concurrency cap.
	dec, leaseEmbCount := eng.AdmitWithOptions(
		"alice",
		"alice_cli",
		"a_llm/embed-a",
		nil,
		policy.AdmitOptions{ExemptConcurrency: true},
	)
	if !dec.Allowed {
		t.Fatalf("expected exempt embedding allowed, got %+v", dec)
	}
	snap := eng.Snapshot()
	if snap.Pools[0].TotalActiveInFlight != 1 || snap.Pools[0].CountedActiveInFlight != 0 {
		t.Fatalf("expected total=1 counted=0 for host_a, got %+v", snap.Pools[0])
	}
	leaseEmbCount.Release()
}

func FuzzPolicyPoolTransitions(f *testing.F) {
	f.Add("host_a", "alice", uint8(1))
	f.Add("host_b", "bob", uint8(2))
	f.Add("unknown", "alice", uint8(3))
	f.Fuzz(func(t *testing.T, pool, user string, op uint8) {
		eng, err := policy.New(multiPoolConfig(), "", time.Now)
		if err != nil {
			t.Fatalf("policy.New: %v", err)
		}
		switch op % 3 {
		case 0:
			_ = eng.SetAccessLevel(pool, user, policy.AccessLevelExclusive, 0)
			_ = eng.SetAccessLevel(pool, user, policy.AccessLevelNormal, 0)
		case 1:
			_, lease := eng.Admit(user, user+"_cli", pool+"/model-a", nil)
			lease.Release()
		case 2:
			_ = eng.ValidatePool(pool)
		}
		_ = eng.Snapshot()
	})
}

func TestCapacityOverrideFollowsConfigTimeout(t *testing.T) {
	sf := filepath.Join(t.TempDir(), "state.yaml")
	cfg := testConfig()
	eng, err := policy.New(cfg, sf, nil)
	require.NoError(t, err)
	require.NoError(t, eng.SetPoolCapacity("mac", 3, nil)) // only the cap
	cfg.Pools = map[string]config.PoolConfig{"mac": {QueueTimeout: new(2 * time.Minute)}}
	eng, err = policy.New(cfg, sf, nil)
	require.NoError(t, err)
	t.Log(eng.StartupWarnings())
	require.Equal(t, 2*time.Minute, eng.Snapshot().Pools[0].QueueTimeout)
}
