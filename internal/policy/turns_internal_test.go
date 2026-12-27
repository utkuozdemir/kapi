package policy

import (
	"context"
	"math/rand/v2"
	"net/http"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

// turnsTest runs requests against one pool with a memory limit of 100 bytes. Models can fill 90 of them.
type turnsTest struct {
	*testing.T

	eng     *Engine
	counted int // of the last requireSaneState call
}

type testRequest struct {
	user     string
	model    string
	sentAt   time.Time
	cancel   context.CancelFunc // disconnects the client
	canceled atomic.Bool
	done     atomic.Bool // admitted or denied
	dec      Decision
	lease    *Lease
}

func (r *testRequest) isDone() bool { return r.done.Load() }

func (r *testRequest) running() bool { return r.isDone() && r.lease != nil }

func turnsTestConfig(maxConc int) config.Config {
	cfg := config.Default()
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}}
	cfg.Pools = map[string]config.PoolConfig{"mac": {MaxConcurrentRequests: maxConc, Memory: 100}}
	cfg.Policy.DefaultMemberAccess = config.MemberAccessAllow
	cfg.Users = make(map[string]config.UserConfig)
	cfg.Clients = make(map[string]config.ClientConfig)
	for _, u := range []string{"alice", "bob", "carol", "dave"} {
		cfg.Users[u] = config.UserConfig{Name: u, Role: config.RoleMember}
		cfg.Clients[u+"_cli"] = config.ClientConfig{User: u, Key: "key-" + u}
	}
	cfg.Models = map[string]config.ModelConfig{
		"mac/big-a": {
			Memory: 60,
		},
		"mac/big-b":   {Memory: 60},
		"mac/small":   {Memory: 20},
		"mac/tiny":    {Memory: 5},
		"mac/huge":    {Memory: 150},
		"mac/mid-a":   {Memory: 35},
		"mac/mid-b":   {Memory: 40},
		"mac/unknown": {},
	}

	return cfg
}

func runTurnsTest(t *testing.T, maxConc int, f func(t *turnsTest)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		f(newTurnsTest(t, turnsTestConfig(maxConc), ""))
	})
}

func newTurnsTest(t *testing.T, cfg config.Config, stateFile string) *turnsTest {
	t.Helper()
	eng, err := New(cfg, stateFile, time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels(
		[]string{
			"mac/big-a",
			"mac/big-b",
			"mac/small",
			"mac/tiny",
			"mac/huge",
			"mac/mid-a",
			"mac/mid-b",
			"mac/unknown",
		},
	)

	return &turnsTest{T: t, eng: eng}
}

func (t *turnsTest) send(user, model string) *testRequest {
	return t.sendWith(user, model, AdmitOptions{})
}

func (t *turnsTest) sendWith(user, model string, opts AdmitOptions) *testRequest {
	ctx, cancel := context.WithCancel(t.Context())
	r := &testRequest{user: user, model: model, sentAt: time.Now(), cancel: cancel}
	go func() {
		r.dec, r.lease = t.eng.AdmitWait(ctx, user, user+"_cli", model, func() { r.canceled.Store(true) }, opts)
		r.done.Store(true)
	}()
	synctest.Wait()

	return r
}

func (t *turnsTest) finish(r *testRequest) {
	t.Helper()
	require.True(t, r.running())
	r.lease.Release()
	synctest.Wait()
}

func (t *turnsTest) wait(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func (t *turnsTest) reason(r *testRequest) WaitReason {
	t.Helper()
	for _, q := range t.eng.Snapshot().QueuedRequests {
		if q.UserID == r.user && q.Model == r.model && q.QueuedAt.Equal(r.sentAt) {
			return q.Reason
		}
	}
	t.Fatalf("the request of %s for %s does not wait", r.user, r.model)

	return ""
}

func (t *turnsTest) blockers(r *testRequest) []Blocker {
	t.Helper()
	for _, q := range t.eng.Snapshot().QueuedRequests {
		if q.UserID == r.user && q.Model == r.model && q.QueuedAt.Equal(r.sentAt) {
			return q.Blockers
		}
	}
	t.Fatalf("the request of %s for %s does not wait", r.user, r.model)

	return nil
}

func TestBlockersOfAWaitingRequest(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		t.setLevel("alice", AccessLevelHigh)
		current := t.send("alice", "mac/big-a")
		waiting := t.send("bob", "mac/big-b")
		blocker := Blocker{UserID: "alice", UserName: "alice", Model: "mac/big-a", State: BlockerRunning}
		require.Equal(t, []Blocker{blocker}, t.blockers(waiting))

		t.finish(current)
		t.wait(time.Minute)
		blocker.State = BlockerKept
		require.Equal(t, []Blocker{blocker}, t.blockers(waiting))
		require.Equal(t, waiting.sentAt.Add(2*time.Minute), t.eng.Snapshot().QueuedRequests[0].GoesFirstAt)

		t.wait(time.Minute)
		require.True(t, waiting.running())
		t.finish(waiting)
		again := t.send("carol", "mac/mid-a")
		blocker = Blocker{UserID: "bob", UserName: "bob", Model: "mac/big-b", State: BlockerRecent}
		require.Equal(t, []Blocker{blocker}, t.blockers(again))
	})
}

func TestShortPauseOfANormalUserIsNotKeptAgainstLow(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		t.setLevel("bob", AccessLevelLow)
		t.finish(t.send("alice", "mac/big-a"))
		waiting := t.send("bob", "mac/big-b")
		require.Equal(t, BlockerRecent, t.blockers(waiting)[0].State)
		t.wait(recentUse)
		require.True(t, waiting.running())
	})
}

func TestBlockerIsTheNextRequest(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		running := t.send("alice", "mac/small")
		next := t.send("bob", "mac/huge")
		require.Equal(t, BlockerRunning, t.blockers(next)[0].State)

		// After the turn of alice, the memory is for bob. The model of carol fits beside the running one, but not
		// beside the next one.
		t.wait(31 * time.Second)
		behind := t.send("carol", "mac/tiny")
		blocker := Blocker{UserID: "bob", UserName: "bob", Model: "mac/huge", State: BlockerNext}
		require.Equal(t, []Blocker{blocker}, t.blockers(behind))
		t.finish(running)
	})
}

func TestBlockersAreTheRunningAndTheNextRequest(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		running := t.send("alice", "mac/big-a")
		t.send("bob", "mac/big-b")
		t.wait(31 * time.Second)
		behind := t.send("carol", "mac/mid-a")
		require.Equal(t, []Blocker{
			{UserID: "alice", UserName: "alice", Model: "mac/big-a", State: BlockerRunning},
			{UserID: "bob", UserName: "bob", Model: "mac/big-b", State: BlockerNext},
		}, t.blockers(behind))
		t.finish(running)
	})
}

func TestRequestsStartWhenTheirModelsFit(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		require.True(t, t.send("alice", "mac/big-a").running())
		require.True(t, t.send("bob", "mac/big-a").running(), "the same model needs memory once")
		require.True(t, t.send("bob", "mac/small").running())
		require.True(t, t.send("carol", "mac/unknown").running(), "the upstream decides when the size is unknown")

		big := t.send("carol", "mac/big-b")
		require.False(t, big.isDone())
		require.Equal(t, WaitForMemory, t.reason(big))
	})
}

func TestModelAboveTheLimitRunsAlone(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		small := t.send("bob", "mac/small")
		huge := t.send("alice", "mac/huge")
		require.False(t, huge.isDone())

		t.finish(small)
		t.wait(recentUse)
		require.True(t, huge.running())
	})
}

func TestSizesAndLimitOfTheUpstream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := turnsTestConfig(0)
		cfg.Pools = nil
		cfg.Models = nil
		tt := newTurnsTest(t, cfg, "")
		limit := int64(100)
		tt.eng.RecordUpstreamRuntime("mac", UpstreamRuntime{
			MemoryLimitBytes: &limit,
			Models: map[string]ModelRuntime{
				"big-a": {SizeBytes: new(int64(60))},
				"big-b": {SizeBytes: new(int64(60))},
			},
		})
		require.True(t, tt.send("alice", "mac/big-a").running())
		require.False(t, tt.send("bob", "mac/big-b").isDone())

		// The last known sizes stay in use when the upstream cannot be polled.
		tt.eng.RecordUpstreamRuntimeError("mac", "timeout")
		require.False(t, tt.send("carol", "mac/big-b").isDone())
	})
}

func TestLimitsOfThePoolAndTheUpstream(t *testing.T) {
	newTest := func(t *testing.T) *turnsTest {
		t.Helper()
		cfg := turnsTestConfig(0) // the pool has 100 bytes
		cfg.Upstreams["images"] = config.UpstreamConfig{URL: "http://127.0.0.1:8001", Pool: "mac"}
		cfg.Models["images/mid"] = config.ModelConfig{Memory: 35}
		cfg.Models["images/big"] = config.ModelConfig{Memory: 80}
		tt := newTurnsTest(t, cfg, "")
		tt.eng.RecordUpstreamRuntime("mac", UpstreamRuntime{MemoryLimitBytes: new(int64(70))})

		return tt
	}

	synctest.Test(t, func(t *testing.T) {
		tt := newTest(t)
		require.True(t, tt.send("alice", "mac/mid-a").running())
		require.False(t, tt.send("bob", "mac/mid-b").isDone(), "the upstream has only 70 bytes")
		require.True(t, tt.send("carol", "images/mid").running(), "the limit of the other upstream does not count")
		require.False(t, tt.send("dave", "images/big").isDone(), "the models of both upstreams are in the pool")
	})

	synctest.Test(t, func(t *testing.T) {
		tt := newTest(t)
		require.True(t, tt.send("alice", "mac/small").running())
		require.False(t, tt.send("bob", "images/big").isDone(), "it is alone on its upstream, but not in the pool")
	})

	synctest.Test(t, func(t *testing.T) {
		tt := newTest(t)
		tt.eng.RecordUpstreamRuntime("mac", UpstreamRuntime{MemoryLimitBytes: new(int64(30))})
		require.True(t, tt.send("alice", "images/mid").running())
		require.True(t, tt.send("bob", "mac/mid-b").running(), "it is alone on its upstream and fits into the pool")
	})
}

func TestTurnEndsAfterItsDuration(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		// Alice keeps two sessions busy.
		first := t.send("alice", "mac/big-a")
		t.wait(3 * time.Second)
		second := t.send("alice", "mac/big-a")
		waiting := t.send("bob", "mac/big-b")
		require.False(t, waiting.isDone())

		for time.Since(waiting.sentAt) < 26*time.Second {
			t.finish(first)
			first = t.send("alice", "mac/big-a")
			require.True(t, first.running(), "alice has the turn")
			first, second = second, first
			t.wait(2 * time.Second)
		}

		t.wait(2 * time.Second) // the turn of alice is over
		t.finish(first)
		late := t.send("alice", "mac/big-a")
		require.False(t, late.isDone(), "a new request must not keep the model in memory")
		require.False(t, waiting.isDone(), "the running request of alice is not interrupted")
		require.False(t, second.canceled.Load())
		t.finish(second)
		require.True(t, waiting.running())

		t.finish(waiting)
		require.False(t, late.isDone())
		t.wait(recentUse)
		require.True(t, late.running())
	})
}

func TestNothingHappensAfterATurnWithoutCompetition(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		for range 30 {
			r := t.send("alice", "mac/big-a")
			require.True(t, r.running())
			t.wait(5 * time.Second)
			t.finish(r)
		}

		// The turn of alice is long over, so bob waits only for the running request.
		r := t.send("alice", "mac/big-a")
		waiting := t.send("bob", "mac/big-b")
		require.False(t, waiting.isDone())
		t.finish(r)
		require.True(t, waiting.running())
	})
}

func TestShortPauseKeepsTheTurn(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		r := t.send("alice", "mac/big-a")
		waiting := t.send("bob", "mac/big-b")
		t.wait(time.Second)
		t.finish(r)
		t.wait(recentUse - time.Second)
		require.False(t, waiting.isDone())

		r = t.send("alice", "mac/big-a")
		require.True(t, r.running())
		t.finish(r)
		t.wait(recentUse)
		require.True(t, waiting.running(), "the turn ends when alice stops")
	})
}

func TestPauseBetweenModelsOfTheSameUser(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		r := t.send("alice", "mac/big-a")
		waiting := t.send("alice", "mac/big-b")
		for range 5 {
			t.finish(r)
			t.wait(time.Second)
			require.False(t, waiting.isDone(), "another agent of alice does not replace the model right away")
			r = t.send("alice", "mac/big-a")
			require.True(t, r.running())
			t.wait(time.Second)
		}
		t.finish(r)
		t.wait(ownRecentUse)
		require.True(t, waiting.running(), "the longer pause protects only against other users")
	})
}

func TestEveryUserGetsATurn(t *testing.T) {
	runTurnsTest(t, 8, func(t *turnsTest) {
		models := map[string]string{"alice": "mac/big-a", "bob": "mac/big-a", "carol": "mac/big-a", "dave": "mac/big-b"}
		users := []string{"alice", "bob", "carol", "dave"}
		current := make(map[string]*testRequest)
		startedAt := make(map[string]time.Time)
		runningTime := make(map[string]time.Duration)
		var longest time.Duration

		for range 1200 { // 20 minutes
			for _, u := range users {
				r := current[u]
				switch {
				case r == nil:
					current[u] = t.send(u, models[u])
				case r.running() && startedAt[u].IsZero():
					startedAt[u] = time.Now()
					longest = max(longest, time.Since(r.sentAt))
				case r.running() && time.Since(startedAt[u]) >= 5*time.Second:
					runningTime[u] += time.Since(startedAt[u])
					t.finish(r)
					delete(startedAt, u)
					current[u] = t.send(u, models[u])
				}
			}
			t.wait(time.Second)
		}

		require.LessOrEqual(t, longest, 2*time.Minute)
		// Three of four turns go to the users of big-a, who can all run at the same time.
		share := float64(runningTime["dave"]) / float64(20*time.Minute)
		require.InDelta(t, 0.25, share, 0.06)
		for _, u := range []string{"alice", "bob", "carol"} {
			require.Greater(t, float64(runningTime[u])/float64(20*time.Minute), 0.55)
		}
	})
}

func TestSmallModelRunsBesideTheOneWhichIsNext(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		r := t.send("alice", "mac/big-a")
		waiting := t.send("bob", "mac/big-b")
		t.wait(31 * time.Second) // it is the turn of bob now, but alice is not finished

		require.True(t, t.send("carol", "mac/small").running())
		require.False(t, t.send("carol", "mac/big-a").isDone())
		require.False(t, waiting.isDone())
		t.finish(r)
		require.True(t, waiting.running(), "small must not keep bob waiting")
	})
}

func TestActiveUsersShareTheSlots(t *testing.T) {
	runTurnsTest(t, 4, func(t *turnsTest) {
		alice := make([]*testRequest, 0, 5)
		for range 5 {
			alice = append(alice, t.send("alice", "mac/big-a"))
		}
		require.True(t, alice[3].running(), "alice is alone and can use every slot")
		require.False(t, alice[4].isDone())
		require.Equal(t, WaitForSlot, t.reason(alice[4]))
		require.True(t, t.sendWith("alice", "mac/tiny", AdmitOptions{ExemptConcurrency: true}).running())

		bob := []*testRequest{t.send("bob", "mac/big-a"), t.send("bob", "mac/big-a"), t.send("bob", "mac/big-a")}
		t.finish(alice[0])
		require.True(t, bob[0].running())
		t.finish(alice[1])
		require.True(t, bob[1].running())
		t.finish(alice[2])
		require.True(t, alice[4].running(), "each of them can use two slots")
		require.False(t, bob[2].isDone())
	})
}

// reject puts the request back into the queue, like the proxy does after a 507.
func (t *turnsTest) reject(r *testRequest) *testRequest {
	t.Helper()
	require.True(t, r.lease.CanRequeue())
	again := &testRequest{user: r.user, model: r.model, sentAt: r.sentAt, cancel: r.cancel}
	go func() {
		again.dec, again.lease = r.lease.Requeue(t.Context())
		again.done.Store(true)
	}()
	synctest.Wait()

	return again
}

func TestRejectedRequestRunsAlone(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		other := t.send("bob", "mac/unknown")
		r := t.send("alice", "mac/big-a")
		require.True(t, r.running())
		again := t.reject(r)
		require.False(t, again.isDone())
		require.Equal(t, WaitForMemory, t.reason(again), "the queue keeps the time of the first attempt")

		t.finish(other)
		t.wait(recentUse)
		require.True(t, again.running())
		require.False(t, again.lease.CanRequeue(), "a second rejection goes to the client")
		beside := t.send("bob", "mac/tiny")
		require.False(t, beside.isDone(), "nothing else starts while it runs")
		t.finish(again)
		require.True(t, beside.running())
	})
}

func TestRejectedRequestDoesNotUseUpTheTurn(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		first := t.send("bob", "mac/big-a")
		r := t.send("alice", "mac/big-b")
		later := t.send("carol", "mac/big-a")
		require.True(t, later.running())
		t.wait(31 * time.Second)
		third := t.send("carol", "mac/big-a")
		require.False(t, third.isDone())
		t.finish(first)
		t.finish(later)
		require.True(t, r.running())
		again := t.reject(r)
		require.True(t, again.running(), "alice is still first")
		require.False(t, third.isDone())
	})
}

func TestQueueTimeoutTellsTheReason(t *testing.T) {
	runTurnsTest(t, 1, func(t *turnsTest) {
		r := t.send("alice", "mac/big-a")
		memory := t.send("bob", "mac/big-b")
		slot := t.send("carol", "mac/big-a")
		t.wait(4*time.Minute - time.Second)
		require.False(t, memory.isDone())
		t.wait(time.Second)

		for _, w := range []*testRequest{memory, slot} {
			require.True(t, w.isDone())
			require.Nil(t, w.lease)
			require.Equal(t, http.StatusServiceUnavailable, w.dec.HTTPStatus)
			require.Equal(t, "pool_busy", w.dec.Reason)
			require.Positive(t, w.dec.RetryAfterSeconds)
			require.False(t, w.dec.NoRetry)
		}
		require.Contains(t, memory.dec.Message, "does not have enough free RAM for this model yet")
		t.finish(r)
	})
}

func TestDisconnectedClientLeavesTheQueue(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		_ = t.send("alice", "mac/big-a")
		waiting := t.send("bob", "mac/big-b")
		t.wait(31 * time.Second)
		behind := t.send("alice", "mac/big-a")
		require.False(t, behind.isDone())

		waiting.cancel()
		synctest.Wait()
		require.Equal(t, "client_canceled", waiting.dec.Reason)
		require.True(t, behind.running(), "nobody waits for memory anymore")
	})
}

func TestUsersCancelTheirOwnWaitingRequests(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		_ = t.send("alice", "mac/big-a")
		waiting := t.send("bob", "mac/big-b")
		id := t.eng.Snapshot().QueuedRequests[0].ID
		require.False(t, t.eng.CancelUserRequest("carol", id))
		require.True(t, t.eng.CancelUserRequest("bob", id))
		synctest.Wait()
		require.Equal(t, "request_canceled", waiting.dec.Reason)
	})
}

func (t *turnsTest) setLevel(user string, level AccessLevel) {
	t.Helper()
	require.NoError(t, t.eng.SetAccessLevel("mac", user, level, 0))
	synctest.Wait()
}

func (t *turnsTest) levels() map[string]AccessLevel {
	out := make(map[string]AccessLevel)
	for _, al := range t.eng.Snapshot().Pools[0].AccessLevels {
		out[al.UserID] = al.Level
	}

	return out
}

func TestHigherLevelGoesFirst(t *testing.T) {
	runTurnsTest(t, 4, func(t *turnsTest) {
		t.setLevel("alice", AccessLevelTop)
		t.setLevel("bob", AccessLevelHigh)
		t.setLevel("dave", AccessLevelLow)
		running := t.send("carol", "mac/big-a")
		low := t.send("dave", "mac/big-b")
		high := t.send("bob", "mac/big-b")
		top := t.send("alice", "mac/huge")
		for _, r := range []*testRequest{low, high, top} {
			require.False(t, r.isDone())
		}
		require.False(t, running.canceled.Load(), "running requests of others finish")

		t.finish(running)
		require.True(t, top.running(), "the higher level does not wait for the end of a turn or a pause")
		t.finish(top)
		require.False(t, high.isDone())
		t.setLevel("alice", AccessLevelNormal)
		require.True(t, high.running())
		require.True(t, low.running(), "the same model")
	})
}

func TestHigherLevelKeepsItsModelsDuringPauses(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		t.setLevel("alice", AccessLevelHigh)
		t.finish(t.send("alice", "mac/big-a"))
		t.wait(time.Minute)

		normal := t.send("bob", "mac/big-b")
		require.False(t, normal.isDone())
		require.Equal(t, WaitForMemory, t.reason(normal))
		require.True(t, t.send("bob", "mac/small").running(), "it fits beside the model of alice")

		t.setLevel("carol", AccessLevelHigh)
		require.True(t, t.send("carol", "mac/big-b").running(), "a long pause does not count for the same level")
		require.True(t, normal.running())
	})
}

func TestLongWaitGoesBeforeHigherLevels(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		t.setLevel("alice", AccessLevelTop)
		current := t.send("alice", "mac/big-a")
		waiting := t.send("bob", "mac/big-b")
		for time.Since(waiting.sentAt) < 2*time.Minute {
			require.False(t, waiting.isDone())
			t.finish(current)
			current = t.send("alice", "mac/big-a")
			require.True(t, current.running())
			t.wait(5 * time.Second)
		}
		next := t.send("alice", "mac/big-a")
		require.False(t, next.isDone(), "bob is next after half of the queue timeout")
		t.finish(current)
		require.True(t, waiting.running())

		t.finish(waiting)
		again := t.send("bob", "mac/big-b")
		require.True(t, again.running(), "the turn of bob holds for its whole duration")
		t.wait(31 * time.Second)
		require.False(t, t.send("bob", "mac/big-b").isDone())
		t.finish(again)
		require.True(t, next.running())
		require.False(t, t.send("bob", "mac/big-b").isDone(), "the time starts again after the turn")
	})
}

func TestLongWaitForASlot(t *testing.T) {
	runTurnsTest(t, 2, func(t *turnsTest) {
		t.setLevel("alice", AccessLevelTop)
		running := []*testRequest{t.send("alice", "mac/big-a"), t.send("alice", "mac/big-a")}
		waiting := []*testRequest{t.send("bob", "mac/big-a"), t.send("bob", "mac/big-a")}
		for time.Since(waiting[0].sentAt) < 2*time.Minute {
			next := t.send("alice", "mac/big-a")
			t.finish(running[0])
			require.True(t, next.running())
			require.False(t, waiting[0].isDone())
			running = []*testRequest{running[1], next}
			t.wait(5 * time.Second)
		}
		next := t.send("alice", "mac/big-a")
		t.finish(running[0])
		require.True(t, waiting[0].running())
		t.finish(running[1])
		require.True(t, next.running())
		t.finish(waiting[0])
		require.True(t, waiting[1].running(), "alice has no waiting request")
	})
}

func TestSlotsAreSharedWithTheSameOrAHigherLevel(t *testing.T) {
	runTurnsTest(t, 4, func(t *turnsTest) {
		t.setLevel("alice", AccessLevelHigh)
		bob := t.send("bob", "mac/big-a")
		for range 3 {
			require.True(t, t.send("alice", "mac/big-a").running(), "bob does not reduce the share of alice")
		}
		require.False(t, t.send("bob", "mac/big-a").isDone())
		t.finish(bob)
	})
}

func TestModelOfAHigherLevelStaysInMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := turnsTestConfig(0)
		cfg.Models["mac/top"] = config.ModelConfig{Memory: 40}
		cfg.Models["mac/other"] = config.ModelConfig{Memory: 35}
		cfg.Models["mac/wanted"] = config.ModelConfig{Memory: 35}
		tt := newTurnsTest(t, cfg, "")
		tt.setLevel("alice", AccessLevelTop)
		_ = tt.send("alice", "mac/top")
		other := tt.send("bob", "mac/other")
		wanted := tt.send("carol", "mac/wanted")
		tt.wait(31 * time.Second)
		second := tt.send("bob", "mac/other")
		require.True(t, second.running(), "bob sent the first request, so their turn comes first")
		tt.wait(31 * time.Second)
		require.True(t, tt.send("alice", "mac/top").running(), "only the model of bob has to leave")
		require.False(t, tt.send("bob", "mac/other").isDone())
		tt.finish(other)
		require.False(t, wanted.isDone())
		tt.finish(second)
		require.True(t, wanted.running())
	})
}

func TestUserTakesTurnsWithTheirOwnModels(t *testing.T) {
	for _, level := range []AccessLevel{AccessLevelLow, AccessLevelNormal, AccessLevelTop, AccessLevelExclusive} {
		runTurnsTest(t, 0, func(t *turnsTest) {
			t.setLevel("alice", level)
			first := t.send("alice", "mac/big-a")
			second := t.send("alice", "mac/big-b")
			require.True(t, t.send("alice", "mac/big-a").running())
			t.wait(31 * time.Second)
			require.False(t, t.send("alice", "mac/big-a").isDone(), "the turn is over, so the other session is next")
			require.False(t, second.isDone())
			require.Positive(t, t.eng.CancelRunningRequests()+1)
			_ = first
		})
	}
}

func TestExclusive(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		set := t.eng.SetAccessLevel
		require.ErrorIs(t, set("mac", "nobody", AccessLevelHigh, 0), ErrUnknownUser)
		require.ErrorIs(t, set("mac", "alice", "highest", 0), ErrInvalidAccessLevel)
		require.ErrorIs(t, set("mac", "alice", AccessLevelLow, time.Hour), ErrInvalidAccessLevel)
		require.ErrorIs(t, set("missing", "alice", AccessLevelExclusive, 0), ErrPoolNotFound)

		bob := t.send("bob", "mac/big-b")
		require.NoError(t, set("mac", "alice", AccessLevelExclusive, 3*time.Minute))
		require.False(t, bob.canceled.Load())

		waiting := t.send("carol", "mac/small")
		require.False(t, waiting.isDone(), "the end is near enough to wait")
		require.Equal(t, WaitForExclusive, t.reason(waiting))
		alice := t.send("alice", "mac/big-b")
		require.True(t, alice.running())

		require.NoError(t, set("mac", "alice", AccessLevelExclusive, time.Hour))
		synctest.Wait()
		require.True(t, waiting.isDone())
		require.Equal(t, "exclusive", waiting.dec.Reason)
		require.True(t, waiting.dec.NoRetry)
		require.NotContains(t, waiting.dec.Message, "alice")
		require.Contains(t, waiting.dec.AdminMessage, "alice")

		t.setLevel("alice", AccessLevelNormal)
		require.True(t, t.send("carol", "mac/small").running())
	})
}

func TestOnlyExclusiveIsForOneUser(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		t.setLevel("alice", AccessLevelExclusive)
		t.setLevel("bob", AccessLevelTop)
		t.setLevel("carol", AccessLevelTop)
		t.setLevel("dave", AccessLevelExclusive)
		require.Equal(t, map[string]AccessLevel{
			"bob": AccessLevelTop, "carol": AccessLevelTop, "dave": AccessLevelExclusive,
		}, t.levels())
		require.Equal(t, "dave", t.eng.Snapshot().Pools[0].AccessLevels[0].UserID, "the highest level comes first")
	})
}

func TestCancelKeepsTheRequestsOfHigherLevels(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		requests := make(map[string]*testRequest)
		for _, u := range []string{"alice", "bob", "carol"} {
			requests[u] = t.send(u, "mac/big-a")
		}
		t.setLevel("alice", AccessLevelTop)
		t.setLevel("bob", AccessLevelHigh)
		t.setLevel("carol", AccessLevelLow)
		require.Equal(t, 1, t.eng.CancelRunningRequests())
		require.True(t, requests["carol"].canceled.Load())

		t.setLevel("alice", AccessLevelExclusive)
		t.eng.CancelRunningRequests()
		require.True(t, requests["bob"].canceled.Load())
		require.False(t, requests["alice"].canceled.Load())
	})
}

func TestAccessLevelEnds(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		t.setLevel("alice", AccessLevelExclusive)
		t.setLevel("dave", AccessLevelLow)
		end := time.Now().Add(DefaultAccessLevelDuration)
		r := t.send("alice", "mac/big-a")
		t.wait(time.Hour)
		t.finish(r)
		require.Equal(t, end, t.eng.Snapshot().Pools[0].AccessLevels[0].Until)

		t.wait(12 * time.Minute)
		waiting := t.send("bob", "mac/big-a")
		require.False(t, waiting.isDone())
		t.wait(3 * time.Minute)
		require.True(t, waiting.running(), "alice was idle for 15 minutes")
		t.wait(24 * time.Hour)
		require.Equal(t, map[string]AccessLevel{"dave": AccessLevelLow}, t.levels(), "low access has no end")
	})

	runTurnsTest(t, 0, func(t *turnsTest) {
		t.setLevel("alice", AccessLevelExclusive)
		_ = t.send("alice", "mac/big-a")
		t.wait(2 * time.Hour)
		require.True(t, t.send("bob", "mac/big-a").running(), "the level also ends while alice is active")
	})

	runTurnsTest(t, 0, func(t *turnsTest) {
		t.setLevel("alice", AccessLevelTop)
		t.wait(16 * time.Minute)
		_ = t.send("alice", "mac/big-a")
		require.Empty(t, t.levels(), "a request after the end does not bring the level back")
	})
}

func TestIndefiniteAccessLevel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		statePath := filepath.Join(t.TempDir(), "state.yaml")
		first := newTurnsTest(t, turnsTestConfig(0), statePath)
		for user, level := range map[string]AccessLevel{"alice": AccessLevelTop, "bob": AccessLevelHigh} {
			require.NoError(t, first.eng.SetAccessLevel("mac", user, level, Indefinitely))
		}
		for _, level := range []AccessLevel{AccessLevelLow, AccessLevelNormal, AccessLevelExclusive} {
			require.ErrorIs(t, first.eng.SetAccessLevel("mac", "carol", level, Indefinitely), ErrInvalidAccessLevel)
		}
		require.ErrorIs(
			t,
			first.eng.SetAccessLevel("mac", "carol", AccessLevelTop, -time.Hour),
			ErrInvalidAccessLevel,
		)

		want := map[string]AccessLevel{"alice": AccessLevelTop, "bob": AccessLevelHigh}
		first.finish(first.send("alice", "mac/big-a"))
		first.wait(14 * time.Minute)
		waiting := first.send("dave", "mac/big-b")
		require.False(t, waiting.running(), "the model of alice stays in memory")
		first.wait(time.Minute)
		require.True(t, waiting.running(), "the model is not kept for longer than 15 minutes")
		first.finish(waiting)
		first.wait(30 * 24 * time.Hour)
		require.Equal(t, want, first.levels())
		require.Zero(t, first.eng.Snapshot().Pools[0].AccessLevels[0].Until)

		second := newTurnsTest(t, turnsTestConfig(0), statePath)
		require.Empty(t, second.eng.StartupWarnings())
		require.Equal(t, want, second.levels())
		second.setLevel("alice", AccessLevelTop)
		second.wait(DefaultAccessLevelDuration)
		require.Equal(t, map[string]AccessLevel{"bob": AccessLevelHigh}, second.levels(), "alice has an end again")
	})
}

func TestPausedUserHasNoLevelAboveNormal(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		t.setLevel("alice", AccessLevelExclusive)
		t.setLevel("dave", AccessLevelLow)
		for _, u := range []string{"alice", "dave"} {
			require.NoError(t, t.eng.SetUserPauseWithReason(u, 0, "", ""))
		}
		require.Equal(t, map[string]AccessLevel{"dave": AccessLevelLow}, t.levels())
		require.True(t, t.send("bob", "mac/big-a").running())
		require.ErrorIs(t, t.eng.SetAccessLevel("mac", "alice", AccessLevelHigh, 0), ErrInvalidAccessLevel)
	})
}

func TestAccessLevelsSurviveRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		statePath := filepath.Join(t.TempDir(), "state.yaml")
		first := newTurnsTest(t, turnsTestConfig(0), statePath)
		require.NoError(t, first.eng.SetAccessLevel("mac", "alice", AccessLevelExclusive, 30*time.Minute))
		first.setLevel("bob", AccessLevelLow)
		first.wait(14 * time.Minute)

		second := newTurnsTest(t, turnsTestConfig(0), statePath)
		require.Empty(t, second.eng.StartupWarnings())
		require.Equal(t, map[string]AccessLevel{"alice": AccessLevelExclusive, "bob": AccessLevelLow}, second.levels())

		second.wait(14 * time.Minute)
		require.Len(t, second.levels(), 2, "the idle time starts again after a restart")
		second.wait(2 * time.Minute)
		require.Len(t, second.levels(), 1)
		third := newTurnsTest(t, turnsTestConfig(0), statePath)
		require.Equal(
			t,
			map[string]AccessLevel{"bob": AccessLevelLow},
			third.levels(),
			"an ended level must not come back",
		)
	})
}

func TestTurnStartsAgainAfterAnIdleTime(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		t.finish(t.send("alice", "mac/big-a"))
		t.wait(time.Hour)
		first := t.send("alice", "mac/big-a")
		waiting := t.send("bob", "mac/big-b")
		t.wait(5 * time.Second)
		second := t.send("alice", "mac/big-a")
		require.True(t, second.running(), "the turn of alice started with the first request")
		t.finish(first)
		t.finish(second)
		require.False(t, waiting.isDone())
	})
}

func TestPolicyChangesReachWaitingRequests(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		_ = t.send("alice", "mac/big-a")
		waiting := t.send("bob", "mac/big-b")
		require.NoError(t, t.eng.SetModelMemberEnabled("mac/big-b", false))
		synctest.Wait()
		require.Equal(t, "model_not_found", waiting.dec.Reason)
	})

	synctest.Test(t, func(t *testing.T) {
		cfg := turnsTestConfig(0)
		cfg.Policy.Budgets = map[string]config.BudgetConfig{
			"session": {Window: time.Hour, MaxActiveTime: time.Minute, Enforce: new(false)},
		}
		tt := newTurnsTest(t, cfg, "")
		tt.eng.RecordBudgetUsage("bob", time.Now(), 2*time.Minute)
		_ = tt.send("alice", "mac/big-a")
		waiting := tt.send("bob", "mac/big-b")
		require.False(t, waiting.isDone())
		require.NoError(t, tt.eng.SetBudgetEnforced("bob", "session", true))
		synctest.Wait()
		require.Equal(t, "budget_exceeded", waiting.dec.Reason)
	})

	synctest.Test(t, func(t *testing.T) {
		cfg := turnsTestConfig(0)
		cfg.Pools = nil
		cfg.Models = nil
		tt := newTurnsTest(t, cfg, "")
		record := func(limit int64) {
			tt.eng.RecordUpstreamRuntime("mac", UpstreamRuntime{
				MemoryLimitBytes: &limit,
				Models: map[string]ModelRuntime{
					"big-a": {SizeBytes: new(int64(0)), MemoryBytes: new(int64(60))},
					"big-b": {SizeBytes: new(int64(60))},
				},
			})
		}
		record(100)
		_ = tt.send("alice", "mac/big-a")
		waiting := tt.send("bob", "mac/big-b")
		require.False(t, waiting.isDone())
		record(200)
		synctest.Wait()
		require.True(t, waiting.running())
	})
}

func TestLongWaitForASlotGoesBeforeATurn(t *testing.T) {
	runTurnsTest(t, 1, func(t *turnsTest) {
		running := t.send("alice", "mac/mid-a")
		slot := t.send("bob", "mac/tiny")
		require.Equal(t, WaitForSlot, t.reason(slot))
		t.wait(time.Minute)
		memory := t.send("carol", "mac/big-a")
		require.Equal(t, WaitForMemory, t.reason(memory))
		t.wait(65 * time.Second)
		t.finish(running)
		require.True(t, slot.running(), "bob has waited for half of the queue timeout")
		t.finish(slot)
		require.True(t, memory.running())
	})
}

func TestTurnDoesNotGoBeforeAHigherLevelWhichWaitsForASlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := turnsTestConfig(1)
		cfg.Models["mac/top"] = config.ModelConfig{Memory: 55}
		tt := newTurnsTest(t, cfg, "")
		tt.setLevel("alice", AccessLevelTop)
		running := tt.send("carol", "mac/mid-a")
		normal := tt.send("bob", "mac/big-b")
		top := tt.send("alice", "mac/top")
		tt.wait(31 * time.Second)
		require.Equal(t, WaitForSlot, tt.reason(top))
		tt.finish(running)
		require.True(t, top.running())
		require.False(t, normal.isDone())
	})
}

func TestTurnDoesNotRunOutWhileItsUserWaitsForASlot(t *testing.T) {
	runTurnsTest(t, 2, func(t *turnsTest) {
		first, second := t.send("dave", "mac/big-a"), t.send("dave", "mac/big-a")
		t.wait(10 * time.Second)
		alice := t.send("alice", "mac/big-a")
		require.Equal(t, WaitForSlot, t.reason(alice))
		t.wait(5 * time.Second)
		bob := t.send("bob", "mac/big-b")
		t.wait(50 * time.Second)
		t.finish(first)
		require.True(t, alice.running(), "alice waited first")
		t.finish(second)
		require.False(t, bob.isDone())
		t.wait(25 * time.Second)
		t.finish(alice)
		again := t.send("alice", "mac/big-a")
		require.True(t, again.running(), "the turn started with the first request of alice")
	})
}

func TestUserWithoutAFreeShareDoesNotHoldTheTurn(t *testing.T) {
	runTurnsTest(t, 4, func(t *turnsTest) {
		t.setLevel("carol", AccessLevelHigh)
		t.finish(t.send("carol", "mac/big-a"))
		small := make([]*testRequest, 0, 4)
		for range 4 {
			small = append(small, t.send("alice", "mac/small"))
		}
		big := t.send("alice", "mac/big-b")
		t.wait(2*time.Minute + time.Second)
		carol := t.send("carol", "mac/big-a")
		require.Equal(t, WaitForSlot, t.reason(carol))
		t.finish(small[0])
		require.True(t, carol.running(), "alice uses more than her share of the slots")
		t.finish(small[1])
		t.finish(small[2])
		require.False(t, big.isDone())
		t.finish(carol)
		t.wait(recentUse)
		require.True(t, big.running())
	})
}

func TestProtectedTurnHoldsAgainstManyKeptModels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := turnsTestConfig(0)
		cfg.Models["mac/small-2"] = config.ModelConfig{Memory: 20}
		tt := newTurnsTest(t, cfg, "")
		tt.setLevel("alice", AccessLevelTop)
		tt.finish(tt.send("alice", "mac/small"))
		tt.finish(tt.send("alice", "mac/small-2"))
		bob := tt.send("bob", "mac/big-b")
		require.False(t, bob.isDone())
		tt.wait(2 * time.Minute)
		require.True(t, bob.running())
		tt.wait(time.Second)
		tt.finish(bob)
		require.True(t, tt.send("bob", "mac/big-b").running())
	})
}

func TestKeptModelsHaveAnAgeLimit(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		t.setLevel("alice", AccessLevelTop)
		t.finish(t.send("alice", "mac/big-a"))
		for range 8 {
			t.wait(2 * time.Minute)
			t.finish(t.send("alice", "mac/tiny"))
		}
		require.True(t, t.send("bob", "mac/big-b").running())
	})
}

func TestUnservedRequestDoesNotKeepItsModel(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		t.setLevel("alice", AccessLevelTop)
		r := t.send("alice", "mac/big-a")
		waiting := t.send("bob", "mac/big-b")
		require.False(t, waiting.isDone())
		r.lease.ReleaseUnserved()
		synctest.Wait()
		require.True(t, waiting.running())
	})
}

func TestRaisedLevelDoesNotBringBackAnOldModel(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		t.finish(t.send("alice", "mac/big-a"))
		t.wait(10 * time.Minute)
		t.setLevel("alice", AccessLevelTop)
		require.True(t, t.send("bob", "mac/big-b").running())
	})
}

func TestLongWaitIsNextAfterTheTurnOfALowerLevelThanAnother(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		t.setLevel("alice", AccessLevelTop)
		t.setLevel("bob", AccessLevelHigh)
		first := t.send("bob", "mac/big-a")
		carol := t.send("carol", "mac/big-b")
		t.wait(110 * time.Second)
		t.eng.mu.Lock()
		t.eng.turns["mac"].give("bob", false, time.Now())
		t.eng.mu.Unlock()
		t.wait(11 * time.Second)
		alice := t.send("alice", "mac/huge")
		t.finish(first)
		require.False(t, alice.isDone())
		t.wait(20 * time.Second)
		require.True(t, carol.running())
		require.False(t, alice.isDone())
	})
}

func TestExpiredLevelIsSavedWithoutTraffic(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		t.setLevel("alice", AccessLevelTop)
		t.wait(16 * time.Minute)
		t.eng.mu.Lock()
		defer t.eng.mu.Unlock()
		require.Empty(t, t.eng.state.AccessLevels["mac"])
	})
}

func TestRejectedRequestKeepsItsPlace(t *testing.T) {
	runTurnsTest(t, 0, func(t *turnsTest) {
		other := t.send("bob", "mac/tiny")
		r := t.send("alice", "mac/big-a")
		t.wait(5 * time.Second)
		again := t.reject(r)
		third := t.send("carol", "mac/huge")
		t.wait(time.Minute)
		t.finish(other)
		t.wait(recentUse)
		require.True(t, again.running())
		require.False(t, third.isDone())
	})
}

func (t *turnsTest) requireSaneState() {
	t.Helper()
	snap := t.eng.Snapshot()
	sizes := map[string]int{
		"mac/big-a": 60,
		"mac/big-b": 60,
		"mac/mid-a": 35,
		"mac/mid-b": 40,
		"mac/small": 20,
		"mac/tiny":  5,
		"mac/huge":  150,
	}
	models := make(map[string]bool)
	for _, r := range snap.ActiveRequestList {
		models[r.Model] = true
	}
	t.eng.mu.Lock()
	for k := range t.eng.turns["mac"].recentModels {
		models[k.model] = true
	}
	t.eng.mu.Unlock()
	total := 0
	for m := range models {
		total += sizes[m]
	}
	require.True(t, total <= 90 || len(models) == 1, "models %v do not fit", models)
	counted := snap.Pools[0].CountedActiveInFlight
	if limit := snap.Pools[0].MaxConcurrentRequests; limit > 0 {
		require.LessOrEqual(t, counted, max(limit, t.counted), "a lower limit does not end running requests")
	}
	t.counted = counted
	for _, q := range snap.QueuedRequests {
		require.Equal(t, q.Reason == WaitForMemory, len(q.Blockers) > 0, "%s: %v", q.Reason, q.Blockers)
		require.True(t, q.GoesFirstAt.IsZero() || q.GoesFirstAt.Before(q.TimeoutAt))
		for _, b := range q.Blockers {
			if b.State == BlockerKept {
				t.eng.mu.Lock()
				level := t.eng.userLevelLocked("mac", b.UserID)
				t.eng.mu.Unlock()
				require.True(t, level.aboveNormal(), "%v", b)
			}
			running := slices.ContainsFunc(snap.ActiveRequestList, func(r ActiveRequestSnapshot) bool {
				return r.UserID == b.UserID && r.Model == b.Model
			})
			require.Equal(t, b.State == BlockerRunning, running && b.State != BlockerNext, "%v", b)
		}
	}
	waitsForOthers := slices.ContainsFunc(snap.QueuedRequests, func(q QueuedRequestSnapshot) bool {
		return q.Reason != WaitForExclusive
	})
	if waitsForOthers && len(snap.ActiveRequestList) == 0 {
		// Only the pause after the last request can keep everybody waiting.
		t.eng.mu.Lock()
		require.NotEmpty(t, t.eng.turns["mac"].recentModels)
		require.NotNil(t, t.eng.turns["mac"].timer)
		t.eng.mu.Unlock()
	}
}

func FuzzTurns(f *testing.F) { //nolint:gocognit // one simulation loop
	f.Add(uint64(1), uint8(0), false)
	f.Add(uint64(2), uint8(4), false)
	f.Add(uint64(3), uint8(1), true)
	f.Add(uint64(4), uint8(8), true)
	f.Fuzz(func(t *testing.T, seed uint64, maxConc uint8, changes bool) {
		runTurnsTest(t, int(maxConc%9), func(t *turnsTest) {
			// Half of it must be enough for a turn of every user.
			const queueTimeout = 10 * time.Minute
			require.NoError(t, t.eng.SetPoolCapacity("mac", int(maxConc%9), new(queueTimeout)))
			rng := rand.New(rand.NewPCG(seed, 0)) //nolint:gosec // test data
			users := []string{"alice", "bob", "carol", "dave"}
			models := []string{"mac/big-a", "mac/big-b", "mac/mid-a", "mac/mid-b", "mac/small", "mac/tiny", "mac/huge"}
			busy := 1 + rng.IntN(6) // a small number sends many requests
			longest := 1 + rng.IntN(75)
			var requests []*testRequest
			ends := make(map[*testRequest]time.Time)
			finished := make(map[*testRequest]bool)
			lastStart := make(map[string]time.Time)
			var lastExclusive time.Time

			change := func() {
				t.requireSaneState() // remembers the running requests before a lower limit
				user := users[rng.IntN(len(users))]
				switch rng.IntN(8) {
				case 0:
					require.NoError(t, t.eng.SetUserPauseWithReason(user, time.Minute, "", ""))
				case 1:
					require.NoError(t, t.eng.SetPoolCapacity("mac", rng.IntN(9), new(queueTimeout)))
				default:
					level := accessLevels[rng.IntN(len(accessLevels))]
					duration := []time.Duration{0, Indefinitely}[rng.IntN(2)]
					if err := t.eng.SetAccessLevel("mac", user, level, duration); err != nil {
						require.ErrorIs(t, err, ErrInvalidAccessLevel, "paused, or a level which cannot be indefinite")
					}
				}
			}
			step := func(send bool) {
				for send && rng.IntN(busy) == 0 && len(requests) < 30 {
					requests = append(requests, t.send(users[rng.IntN(len(users))], models[rng.IntN(len(models))]))
				}
				if changes && rng.IntN(40) == 0 {
					change()
				}
				if send && len(requests) > 0 && rng.IntN(20) == 0 {
					requests[rng.IntN(len(requests))].cancel()
				}
				t.wait(time.Second)
				if t.eng.Snapshot().PoolUserAccess["mac"]["alice"].State == AccessDeniedExclusive ||
					t.eng.Snapshot().PoolUserAccess["mac"]["bob"].State == AccessDeniedExclusive {
					lastExclusive = time.Now()
				}
				for i, r := range requests {
					if r.isDone() && r.lease == nil && r.dec.Reason == "pool_busy" {
						require.True(t, lastStart[r.user].After(r.sentAt) || lastExclusive.After(r.sentAt),
							"%s got nothing for the whole queue timeout", r.user)
					}
					if !r.running() {
						continue
					}
					if end, ok := ends[r]; !ok {
						if rng.IntN(20) == 0 && r.lease.CanRequeue() {
							requests[i] = t.reject(r)

							continue
						}
						lastStart[r.user] = time.Now()
						ends[r] = time.Now().Add(time.Duration(rng.IntN(longest)) * time.Second)
					} else if !time.Now().Before(end) {
						t.finish(r)
						finished[r] = true
					}
					t.requireSaneState()
				}
				requests = slices.DeleteFunc(requests, func(r *testRequest) bool {
					return (r.isDone() && r.lease == nil) || finished[r]
				})
				t.requireSaneState()
			}

			for range 1500 {
				step(true)
			}
			changes = false
			for i := 0; len(requests) > 0; i++ {
				require.Less(t, i, 1200, "a request is stuck")
				step(false)
			}
			require.Empty(t, t.eng.Snapshot().QueuedRequests)
			require.Empty(t, t.eng.Snapshot().ActiveRequestList)
			require.Zero(t, t.eng.queuedBodyBytes)
		})
	})
}
