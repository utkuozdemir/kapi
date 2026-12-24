package policy

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

func newQueueTestEngine(t *testing.T, maxConc int, timeout time.Duration, nowFn func() time.Time) *Engine {
	t.Helper()

	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Upstream.MaxConcurrentRequests = maxConc
	cfg.Upstream.QueueTimeout = timeout
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleMember},
		"bob":   {Name: "Bob", Role: config.RoleMember},
		"carol": {Name: "Carol", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "k-a"},
		"bob_cli":   {User: "bob", Key: "k-b"},
		"carol_cli": {User: "carol", Key: "k-c"},
	}

	eng, err := New(cfg, "", nowFn)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})

	return eng
}

func TestQueueDisabledByDefault(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := newQueueTestEngine(t, 1, 0, func() time.Time { return now })

	dec1, lease1 := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.True(t, dec1.Allowed)
	defer lease1.Release()

	dec2, lease2 := eng.AdmitWait(t.Context(), "bob", "bob_cli", "m1", func() {}, AdmitOptions{})
	require.False(t, dec2.Allowed)
	require.Equal(t, "server_busy", dec2.Reason)
	require.Nil(t, lease2)
}

func TestQueueFewestActiveFirstAndNoBarging(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := newQueueTestEngine(t, 2, 5*time.Second, func() time.Time { return now })

	// Alice holds both slots.
	_, a1 := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	_, a2 := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.NotNil(t, a1)
	require.NotNil(t, a2)

	type res struct {
		who   string
		dec   Decision
		lease *Lease
	}
	order := make(chan res, 2)

	// Alice queues first, Bob queues second.
	go func() {
		dec, l := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
		order <- res{who: "alice", dec: dec, lease: l}
	}()
	require.Eventually(t, func() bool {
		return eng.Snapshot().Groups[0].QueuedRequests == 1
	}, time.Second, 2*time.Millisecond)

	go func() {
		dec, l := eng.AdmitWait(t.Context(), "bob", "bob_cli", "m1", func() {}, AdmitOptions{})
		order <- res{who: "bob", dec: dec, lease: l}
	}()
	require.Eventually(t, func() bool {
		return eng.Snapshot().Groups[0].QueuedRequests == 2
	}, time.Second, 2*time.Millisecond)

	// Fresh Carol arrival cannot barge ahead of waiters even with a direct Admit call.
	decBarged, lBarged := eng.AdmitWithOptions("carol", "carol_cli", "m1", func() {}, AdmitOptions{})
	require.False(t, decBarged.Allowed)
	require.Equal(t, "server_busy", decBarged.Reason)
	require.Nil(t, lBarged)

	// Releasing one slot must dispatch Bob (0 active) ahead of Alice (1 active).
	a1.Release()
	first := <-order
	require.True(t, first.dec.Allowed)
	require.Equal(t, "bob", first.who)

	a2.Release()
	second := <-order
	require.True(t, second.dec.Allowed)
	require.Equal(t, "alice", second.who)

	first.lease.Release()
	second.lease.Release()
	require.Equal(t, 0, eng.Snapshot().Groups[0].QueuedRequests)
}

func TestQueueWaitReportsDurationReasonAndGroup(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := newQueueTestEngine(t, 1, time.Minute, func() time.Time { return now })

	_, alice := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.NotNil(t, alice)
	require.Equal(t, time.Duration(0), alice.QueueWait())
	require.Equal(t, WaitReason(""), alice.QueueWaitReason())

	type res struct {
		dec   Decision
		lease *Lease
	}
	ch := make(chan res, 1)
	go func() {
		dec, l := eng.AdmitWait(t.Context(), "bob", "bob_cli", "m1", func() {}, AdmitOptions{})
		ch <- res{dec, l}
	}()
	require.Eventually(t, func() bool {
		return eng.Snapshot().Groups[0].QueuedRequests == 1
	}, time.Second, 2*time.Millisecond)

	now = now.Add(7 * time.Second)
	alice.Release()

	got := <-ch
	require.True(t, got.dec.Allowed)
	require.Equal(t, 7*time.Second, got.lease.QueueWait())
	require.Equal(t, WaitForSlot, got.lease.QueueWaitReason())
	require.Equal(t, "default", got.lease.GroupID())
	got.lease.Release()
}

func TestQueueWaitSumsSegmentsAcrossRequeue(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	// A waiter that has already spent 3 seconds in a finished segment and started its
	// current segment 4 seconds ago reports both segments, not just the last one.
	w := &queueWaiter{
		waited:    true,
		waitTotal: 3 * time.Second,
		waitStart: now.Add(-4 * time.Second),
		reason:    WaitForSlot,
	}
	lease := &Lease{req: &activeReq{groupID: "default"}, startedAt: now, waiter: w}
	require.Equal(t, 7*time.Second, lease.QueueWait())
	require.Equal(t, WaitForSlot, lease.QueueWaitReason())
	require.Equal(t, "default", lease.GroupID())

	w.waited = false
	require.Equal(t, time.Duration(0), lease.QueueWait())
	require.Equal(t, WaitReason(""), lease.QueueWaitReason())
}

func TestQueueWaitRequeueDoesNotCountUpstreamAttempt(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := newQueueTestEngine(t, 1, time.Minute, func() time.Time { return now })

	_, alice := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.NotNil(t, alice)

	type res struct {
		dec   Decision
		lease *Lease
	}
	ch := make(chan res, 1)
	go func() {
		dec, l := eng.AdmitWait(t.Context(), "bob", "bob_cli", "m1", func() {}, AdmitOptions{})
		ch <- res{dec, l}
	}()
	require.Eventually(t, func() bool {
		return eng.Snapshot().Groups[0].QueuedRequests == 1
	}, time.Second, 2*time.Millisecond)

	now = now.Add(3 * time.Second)
	alice.Release()
	got := <-ch
	require.True(t, got.dec.Allowed)
	require.Equal(t, 3*time.Second, got.lease.QueueWait())

	// The upstream attempt takes 30 seconds of clock time. Requeueing must not add it to the wait.
	now = now.Add(30 * time.Second)
	dec, lease := got.lease.Requeue(t.Context())
	require.True(t, dec.Allowed)
	require.Equal(t, 3*time.Second, lease.QueueWait(), "only the first queue segment, not the upstream attempt")
	lease.Release()
}

func TestQueueWaitZeroWhenQueueDisabled(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := newQueueTestEngine(t, 1, 0, func() time.Time { return now })

	_, lease := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.NotNil(t, lease)
	require.Equal(t, time.Duration(0), lease.QueueWait())
	require.Equal(t, WaitReason(""), lease.QueueWaitReason())
	lease.Release()
}

func TestQueueUsersTakeTurnsWithSingleSlot(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := newQueueTestEngine(t, 1, 5*time.Second, func() time.Time { return now })

	type res struct {
		who   string
		lease *Lease
	}
	order := make(chan res, 4)
	_, lease := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.NotNil(t, lease)

	// Alice queues three requests before Bob queues his only one.
	for i, who := range []string{"alice", "alice", "alice", "bob"} {
		go func() {
			_, l := eng.AdmitWait(t.Context(), who, who+"_cli", "m1", func() {}, AdmitOptions{})
			order <- res{who: who, lease: l}
		}()
		require.Eventually(t, func() bool {
			return eng.Snapshot().Groups[0].QueuedRequests == i+1
		}, time.Second, 2*time.Millisecond)
	}

	got := make([]string, 0, 4)
	for range 4 {
		lease.Release()
		r := <-order
		require.NotNil(t, r.lease)
		got = append(got, r.who)
		lease = r.lease
	}
	lease.Release()
	require.Equal(t, []string{"bob", "alice", "alice", "alice"}, got)
}

func TestQueueLengthIsBounded(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := newQueueTestEngine(t, 1, 5*time.Second, func() time.Time { return now })
	_, lease := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.NotNil(t, lease)

	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	for range maxQueuedRequests {
		wg.Go(func() {
			_, _ = eng.AdmitWait(ctx, "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
		})
	}
	require.Eventually(t, func() bool {
		return eng.Snapshot().Groups[0].QueuedRequests == maxQueuedRequests
	}, time.Second, 2*time.Millisecond)

	dec, _ := eng.AdmitWait(t.Context(), "bob", "bob_cli", "m1", func() {}, AdmitOptions{})
	require.False(t, dec.Allowed)
	require.Equal(t, "server_busy", dec.Reason)
	require.Equal(t, http.StatusServiceUnavailable, dec.HTTPStatus)

	cancel()
	wg.Wait()
	lease.Release()
}

func TestQueuePolicyRecheckCancelAndTimeout(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := newQueueTestEngine(t, 1, 80*time.Millisecond, func() time.Time { return now })

	_, l1 := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.NotNil(t, l1)

	// Waiter canceled by client context returns 499 and frees RAM guard.
	ctx, cancel := context.WithCancel(t.Context())
	cancelDone := make(chan Decision, 1)
	go func() {
		dec, _ := eng.AdmitWait(ctx, "bob", "bob_cli", "m1", func() {}, AdmitOptions{BodyBytes: 1024})
		cancelDone <- dec
	}()
	require.Eventually(t, func() bool {
		return eng.Snapshot().Groups[0].QueuedRequests == 1
	}, time.Second, 2*time.Millisecond)
	cancel()
	cDec := <-cancelDone
	require.False(t, cDec.Allowed)
	require.Equal(t, 499, cDec.HTTPStatus)
	require.Equal(t, "client_canceled", cDec.Reason)

	eng.mu.Lock()
	require.Equal(t, int64(0), eng.queuedBodyBytes)
	eng.mu.Unlock()

	// Waiter that hits queue timeout returns 503 server_busy.
	timeoutDone := make(chan Decision, 1)
	go func() {
		dec, _ := eng.AdmitWait(t.Context(), "bob", "bob_cli", "m1", func() {}, AdmitOptions{})
		timeoutDone <- dec
	}()
	tDec := <-timeoutDone
	require.False(t, tDec.Allowed)
	require.Equal(t, http.StatusServiceUnavailable, tDec.HTTPStatus)
	require.Equal(t, "server_busy", tDec.Reason)
	require.GreaterOrEqual(t, tDec.RetryAfterSeconds, 1)
	require.Less(t, tDec.RetryAfterSeconds, 60)

	// Maintenance enabled while queued immediately drains parked waiters with maintenance denial.
	maintDone := make(chan Decision, 1)
	go func() {
		dec, _ := eng.AdmitWait(t.Context(), "bob", "bob_cli", "m1", func() {}, AdmitOptions{})
		maintDone <- dec
	}()
	require.Eventually(t, func() bool {
		return eng.Snapshot().Groups[0].QueuedRequests == 1
	}, time.Second, 2*time.Millisecond)
	require.NoError(t, eng.SetMaintenance(true, "updating"))
	mDec := <-maintDone
	require.False(t, mDec.Allowed)
	require.Equal(t, "maintenance", mDec.Reason)
	require.True(t, mDec.NoRetry)
	l1.Release()
}

func TestQueueRAMGuard(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := newQueueTestEngine(t, 1, 5*time.Second, func() time.Time { return now })

	_, l1 := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.NotNil(t, l1)

	done := make(chan Decision, 1)
	go func() {
		dec, l := eng.AdmitWait(
			t.Context(),
			"bob",
			"bob_cli",
			"m1",
			func() {},
			AdmitOptions{BodyBytes: int(maxQueuedBodyBytes)},
		)
		if l != nil {
			l.Release()
		}
		done <- dec
	}()
	require.Eventually(t, func() bool {
		return eng.Snapshot().Groups[0].QueuedRequests == 1
	}, time.Second, 2*time.Millisecond)

	// A second waiter that pushes past 64 MiB is rejected immediately with server_busy.
	decOver, lOver := eng.AdmitWait(t.Context(), "carol", "carol_cli", "m1", func() {}, AdmitOptions{BodyBytes: 1})
	require.False(t, decOver.Allowed)
	require.Equal(t, "server_busy", decOver.Reason)
	require.Nil(t, lOver)

	l1.Release()
	decBob := <-done
	require.True(t, decBob.Allowed)
	eng.mu.Lock()
	require.Equal(t, int64(0), eng.queuedBodyBytes)
	eng.mu.Unlock()
}

func TestAdaptiveRetryAfterEWMA(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := newQueueTestEngine(t, 1, 0, func() time.Time { return now })

	// Warm up EWMA with 6 completions of ~40s each.
	for range 6 {
		dec, l := eng.AdmitWithOptions("alice", "alice_cli", "m1", func() {}, AdmitOptions{})
		require.True(t, dec.Allowed)
		now = now.Add(40 * time.Second)
		l.Release()
	}

	// Hold slot for 10s -> remaining EWMA is ~30s, so Retry-After should exceed the static 15s cap.
	dec, l := eng.AdmitWithOptions("alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.True(t, dec.Allowed)
	now = now.Add(10 * time.Second)

	denied, _ := eng.AdmitWithOptions("bob", "bob_cli", "m1", func() {}, AdmitOptions{})
	require.False(t, denied.Allowed)
	require.Equal(t, "server_busy", denied.Reason)
	require.GreaterOrEqual(t, denied.RetryAfterSeconds, 25)
	require.LessOrEqual(t, denied.RetryAfterSeconds, 59)
	l.Release()
}

func TestGroupCapacityOverridesAndDrain(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	statePath := filepath.Join(t.TempDir(), "state.yaml")

	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Upstream.MaxConcurrentRequests = 1
	cfg.Upstream.QueueTimeout = 5 * time.Second
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleMember},
		"bob":   {Name: "Bob", Role: config.RoleMember},
		"carol": {Name: "Carol", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "k-a"},
		"bob_cli":   {User: "bob", Key: "k-b"},
		"carol_cli": {User: "carol", Key: "k-c"},
	}

	eng, err := New(cfg, statePath, func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})

	// Invalid overrides are rejected.
	require.ErrorIs(t, eng.SetGroupCapacity("default", -1, new(time.Duration(0))), ErrInvalidCapacity)
	require.ErrorIs(t, eng.SetGroupCapacity("default", 2, new(-time.Second)), ErrInvalidCapacity)
	require.ErrorIs(t, eng.SetGroupCapacity("unknown", 2, new(time.Duration(0))), ErrGroupNotFound)

	// Park two waiters behind Alice's active request.
	_, l1 := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.NotNil(t, l1)

	type admitted struct {
		dec   Decision
		lease *Lease
	}
	bobCh := make(chan admitted, 1)
	carolCh := make(chan admitted, 1)
	go func() {
		dec, l := eng.AdmitWait(t.Context(), "bob", "bob_cli", "m1", func() {}, AdmitOptions{})
		bobCh <- admitted{dec: dec, lease: l}
	}()
	go func() {
		dec, l := eng.AdmitWait(t.Context(), "carol", "carol_cli", "m1", func() {}, AdmitOptions{})
		carolCh <- admitted{dec: dec, lease: l}
	}()
	require.Eventually(t, func() bool {
		return len(eng.Snapshot().QueuedRequests) == 2
	}, time.Second, 2*time.Millisecond)

	// Capture Bob's queued ID before promotion.
	var bobQueuedID uint64
	for _, q := range eng.Snapshot().QueuedRequests {
		if q.UserID == "bob" {
			bobQueuedID = q.ID
		}
	}
	require.NotZero(t, bobQueuedID)

	// Raising cap to 0 (unlimited) immediately drains all parked waiters and keeps their IDs.
	require.NoError(t, eng.SetGroupCapacity("default", 0, new(time.Duration(0))))
	bRes := <-bobCh
	cRes := <-carolCh
	require.True(t, bRes.dec.Allowed)
	require.True(t, cRes.dec.Allowed)

	snap := eng.Snapshot()
	require.True(t, snap.Groups[0].CapacityOverridden)
	require.Equal(t, 0, snap.Groups[0].MaxConcurrentRequests)
	require.Zero(t, snap.Groups[0].QueueTimeout)
	foundSameID := false
	for _, req := range snap.ActiveRequestList {
		if req.ID == bobQueuedID && req.UserID == "bob" {
			foundSameID = true
		}
	}
	require.True(t, foundSameID, "waiter ID must stay stable across promotion")

	// Lowering cap while requests are active lets them keep running.
	require.NoError(t, eng.SetGroupCapacity("default", 1, new(15*time.Second)))
	require.Equal(t, 3, eng.Snapshot().CountedActiveInFlight)

	l1.Release()
	bRes.lease.Release()
	cRes.lease.Release()

	// Matching configured defaults removes the override automatically.
	require.NoError(t, eng.SetGroupCapacity("default", 1, new(5*time.Second)))
	require.False(t, eng.Snapshot().Groups[0].CapacityOverridden)

	// Reset is idempotent for known groups and 404 for unknown groups.
	require.NoError(t, eng.ResetGroupCapacity("default"))
	require.ErrorIs(t, eng.ResetGroupCapacity("missing"), ErrGroupNotFound)
}

func TestCancelAndAbortQueuedWaiters(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := newQueueTestEngine(t, 1, 5*time.Second, func() time.Time { return now })

	_, l1 := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.NotNil(t, l1)

	bobDone := make(chan Decision, 1)
	go func() {
		dec, _ := eng.AdmitWait(t.Context(), "bob", "bob_cli", "m1", func() {}, AdmitOptions{})
		bobDone <- dec
	}()
	require.Eventually(t, func() bool {
		return len(eng.Snapshot().QueuedRequests) == 1
	}, time.Second, 2*time.Millisecond)

	waiterID := eng.Snapshot().QueuedRequests[0].ID
	require.True(t, eng.CancelRequest(waiterID))
	bDec := <-bobDone
	require.False(t, bDec.Allowed)
	require.Equal(t, http.StatusServiceUnavailable, bDec.HTTPStatus)
	require.Equal(t, "request_aborted", bDec.Reason)
	require.True(t, bDec.NoRetry)

	bobDone2 := make(chan Decision, 1)
	go func() {
		dec, _ := eng.AdmitWait(t.Context(), "bob", "bob_cli", "m1", func() {}, AdmitOptions{})
		bobDone2 <- dec
	}()
	require.Eventually(t, func() bool {
		return len(eng.Snapshot().QueuedRequests) == 1
	}, time.Second, 2*time.Millisecond)

	require.Equal(t, 1, eng.AbortRequestsInGroup("default"), "waiting requests are not canceled")
	l1.Release()
	require.True(t, (<-bobDone2).Allowed)
}

func TestReloadDropsInvalidCapacityOverrides(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.yaml")
	raw := `group_capacity_overrides:
  default:
    max_concurrent_requests: 3
    max_queued_requests: 3
    queue_timeout: soon
  ghost:
    max_concurrent_requests: 2
    max_queued_requests: 0
`
	require.NoError(t, os.WriteFile(statePath, []byte(raw), 0o600))

	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Upstream.MaxConcurrentRequests = 2
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleMember}}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "k-a"}}

	eng, err := New(cfg, statePath, time.Now)
	require.NoError(t, err)
	snap := eng.Snapshot()
	require.Equal(t, 2, snap.Groups[0].MaxConcurrentRequests)
	require.False(t, snap.Groups[0].CapacityOverridden)
	require.Len(t, eng.StartupWarnings(), 2)

	// An override matching configured defaults is removed cleanly on startup with no warning.
	matchStatePath := filepath.Join(t.TempDir(), "state-match.yaml")
	matchRaw := `group_capacity_overrides:
  default:
    max_concurrent_requests: 2
    max_queued_requests: 0
    queue_timeout: 4m
`
	require.NoError(t, os.WriteFile(matchStatePath, []byte(matchRaw), 0o600))
	matchEng, err := New(cfg, matchStatePath, time.Now)
	require.NoError(t, err)
	require.False(t, matchEng.Snapshot().Groups[0].CapacityOverridden)
	require.Empty(t, matchEng.StartupWarnings())
}

func TestGroupCapacityPersistFailureRollsBack(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	eng := newQueueTestEngine(t, 1, 5*time.Second, func() time.Time { return now })
	// Point stateFile at an existing directory so atomic write/rename fails.
	eng.stateFile = dir

	_, l1 := eng.AdmitWait(t.Context(), "alice", "alice_cli", "m1", func() {}, AdmitOptions{})
	require.NotNil(t, l1)

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = eng.AdmitWait(t.Context(), "bob", "bob_cli", "m1", func() {}, AdmitOptions{})
	}()
	require.Eventually(t, func() bool {
		return len(eng.Snapshot().QueuedRequests) == 1
	}, time.Second, 2*time.Millisecond)

	require.Error(t, eng.SetGroupCapacity("default", 0, new(time.Duration(0))))
	snap := eng.Snapshot()
	require.False(t, snap.Groups[0].CapacityOverridden)
	require.Equal(t, 1, snap.Groups[0].MaxConcurrentRequests)
	require.Len(t, snap.QueuedRequests, 1)

	l1.Release()
	<-done
}

func assertQueueFuzzInvariants(t *testing.T, eng *Engine) {
	t.Helper()
	snap := eng.Snapshot()
	seen := make(map[uint64]bool, len(snap.ActiveRequestList)+len(snap.QueuedRequests))
	for _, r := range snap.ActiveRequestList {
		require.False(t, seen[r.ID])
		seen[r.ID] = true
	}
	for _, q := range snap.QueuedRequests {
		require.False(t, seen[q.ID])
		seen[q.ID] = true
	}
	eng.mu.Lock()
	require.GreaterOrEqual(t, eng.queuedBodyBytes, int64(0))
	eng.mu.Unlock()
}

func runQueueFuzzCapacityOp(eng *Engine, op byte) {
	switch op % 3 {
	case 0:
		_ = eng.SetGroupCapacity("default", 0, new(time.Duration(0)))
	case 1:
		_ = eng.SetGroupCapacity("default", 1, new(20*time.Millisecond))
	default:
		_ = eng.ResetGroupCapacity("default")
	}
}

func runQueueFuzzCancelOp(eng *Engine) {
	snap := eng.Snapshot()
	if len(snap.QueuedRequests) > 0 {
		_ = eng.CancelRequest(snap.QueuedRequests[0].ID)

		return
	}
	_ = eng.AbortRequestsInGroup("default")
}

func FuzzQueueTransitions(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8})
	f.Add([]byte{0, 0, 1, 1, 2, 3, 2, 4, 5, 5, 6, 7})

	f.Fuzz(func(t *testing.T, ops []byte) {
		now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
		eng := newQueueTestEngine(t, 2, 30*time.Millisecond, func() time.Time { return now })
		users := []struct{ id, cli string }{
			{"alice", "alice_cli"},
			{"bob", "bob_cli"},
			{"carol", "carol_cli"},
		}

		var (
			mu      sync.Mutex
			leases  []*Lease
			cancels []context.CancelFunc
			wg      sync.WaitGroup
		)

		for _, op := range ops {
			u := users[int(op)%len(users)]
			switch op % 8 {
			case 0, 1:
				ctx, cancel := context.WithCancel(t.Context())
				mu.Lock()
				cancels = append(cancels, cancel)
				mu.Unlock()
				wg.Add(1)
				go func(uid, cid string, bodyBytes int) {
					defer wg.Done()
					dec, l := eng.AdmitWait(ctx, uid, cid, "m1", func() {}, AdmitOptions{BodyBytes: bodyBytes})
					if dec.Allowed && l != nil {
						mu.Lock()
						leases = append(leases, l)
						mu.Unlock()
					}
				}(u.id, u.cli, int(op)*16)
			case 2:
				mu.Lock()
				if len(leases) > 0 {
					l := leases[0]
					leases = leases[1:]
					mu.Unlock()
					l.Release()
				} else {
					mu.Unlock()
				}
			case 3:
				mu.Lock()
				if len(cancels) > 0 {
					c := cancels[0]
					cancels = cancels[1:]
					mu.Unlock()
					c()
				} else {
					mu.Unlock()
				}
			case 4:
				assertQueueFuzzInvariants(t, eng)
			case 5:
				runQueueFuzzCapacityOp(eng, op)
			case 6:
				runQueueFuzzCancelOp(eng)
			case 7:
				_ = eng.SetMaintenance(op&16 != 0, "fuzz")
			}
		}

		mu.Lock()
		for _, c := range cancels {
			c()
		}
		for _, l := range leases {
			l.Release()
		}
		leases = nil
		mu.Unlock()

		wg.Wait()

		mu.Lock()
		for _, l := range leases {
			l.Release()
		}
		mu.Unlock()

		eng.mu.Lock()
		require.Empty(t, eng.waiters["default"])
		require.Equal(t, int64(0), eng.queuedBodyBytes)
		require.Equal(t, 0, eng.countedActiveInGroupLocked("default"))
		eng.mu.Unlock()
	})
}
