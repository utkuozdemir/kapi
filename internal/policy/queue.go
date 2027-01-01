package policy

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"slices"
	"time"
)

const (
	maxQueuedBodyBytes    int64 = 64 << 20 // 64 MiB, for all pools together
	maxQueuedRequests           = 32       // Per pool. The queue timeout keeps the queue short, this only bounds bursts.
	ewmaAlpha                   = 0.2
	ewmaMinSamples              = 5
	ewmaMinSampleSecs           = 2.0
	ewmaMaxSampleSecs           = 300.0
	maxAdaptiveRetryAfter       = 59
)

type ewmaDuration struct {
	value   float64
	samples int
}

type admitResult struct {
	dec   Decision
	lease *Lease
}

type queueWaiter struct {
	id        uint64
	userID    string
	userName  string
	clientID  string
	model     string
	queuedAt  time.Time
	timeoutAt time.Time
	cancel    context.CancelFunc
	opts      AdmitOptions
	canWait   bool
	runAlone  bool // the upstream rejected the first attempt, so nothing else can run beside this one
	reason    WaitReason
	blockers  []Blocker // only while it waits for memory
	ch        chan admitResult

	goesFirstAt time.Time // see overdueAt, zero while it waits for the end of exclusive access
}

func (e *Engine) recordPoolDurationLocked(poolID string, elapsed float64) {
	if elapsed <= 0 {
		return
	}
	sample := min(max(elapsed, ewmaMinSampleSecs), ewmaMaxSampleSecs)
	ew := e.poolEWMA[poolID]
	if ew == nil {
		e.poolEWMA[poolID] = &ewmaDuration{value: sample, samples: 1}
		return
	}
	ew.value = ewmaAlpha*sample + (1-ewmaAlpha)*ew.value
	ew.samples++
}

func (e *Engine) busyDecisionLocked(poolID string, waitedFor WaitReason, now time.Time) Decision {
	secs := nextCapacityRetryAfterSecs()
	if ew := e.poolEWMA[poolID]; ew != nil && ew.samples >= ewmaMinSamples {
		bestRemaining := 0.0
		found := false
		for _, req := range e.active {
			if req.exemptConcurrency || req.poolID != poolID {
				continue
			}
			rem := ew.value - now.Sub(req.startedAt).Seconds()
			if rem > 0 && (!found || rem < bestRemaining) {
				bestRemaining = rem
				found = true
			}
		}
		if found {
			jitter := rand.IntN(4) //nolint:gosec // Non-cryptographic retry jitter.
			secs = min(max(int(math.Ceil(bestRemaining))+jitter, minRetryAfterSecs), maxAdaptiveRetryAfter)
		}
	}

	cause := "is at capacity"
	switch waitedFor {
	case WaitForMemory:
		cause = "does not have enough free RAM for this model yet"
	case WaitForExclusive:
		cause = "is used exclusively by another user"
	case WaitForSlot:
	}

	return Decision{
		HTTPStatus:        http.StatusServiceUnavailable,
		Reason:            "pool_busy",
		Message:           fmt.Sprintf("%s %s, retry in %ds", e.poolTargetLabelLocked(poolID), cause, secs),
		RetryAfterSeconds: secs,
		ConcurrencyLimit:  e.poolMaxConcurrentLocked(poolID),
	}
}

// Admit starts a request without waiting in the queue, or denies it.
func (e *Engine) Admit(userID, clientID, model string, cancel context.CancelFunc) (Decision, *Lease) {
	return e.AdmitWithOptions(userID, clientID, model, cancel, AdmitOptions{})
}

// AdmitWithOptions is Admit with per-request options.
func (e *Engine) AdmitWithOptions(
	userID, clientID, model string,
	cancel context.CancelFunc,
	opts AdmitOptions,
) (Decision, *Lease) {
	return e.admit(context.Background(), userID, clientID, model, cancel, opts, false)
}

// CheckTokenCount reports whether the user can count tokens now. It has the same access checks as a request, but
// counting is not part of the schedule. It is denied while the model is not loaded, because loading it can take
// the memory which the requests of other users need.
func (e *Engine) CheckTokenCount(userID, clientID, model string) Decision {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := e.now()
	e.expireLocked(now)
	poolID := e.poolOf(model)
	w := &queueWaiter{userID: userID, clientID: clientID, model: model}
	if dec, denied := e.checkPolicyLocked(poolID, w, now); denied {
		return dec
	}

	if state := e.modelStateLocked(model); state != "" && state != ModelStateLoaded {
		return Decision{
			HTTPStatus: http.StatusServiceUnavailable,
			Reason:     "pool_busy",
			Message:    fmt.Sprintf("Tokens cannot be counted while model %q is not loaded", model),
			NoRetry:    true,
		}
	}

	return Decision{Allowed: true}
}

// AdmitWait starts a request when the policy allows it, or denies it. When the model does not fit into memory or
// all slots are taken, it waits in the queue of the pool until the request can start, the queue timeout
// expires, or ctx is canceled.
func (e *Engine) AdmitWait(
	ctx context.Context,
	userID, clientID, model string,
	cancel context.CancelFunc,
	opts AdmitOptions,
) (Decision, *Lease) {
	return e.admit(ctx, userID, clientID, model, cancel, opts, true)
}

func (e *Engine) admit(
	ctx context.Context,
	userID, clientID, model string,
	cancel context.CancelFunc,
	opts AdmitOptions,
	canWait bool,
) (Decision, *Lease) {
	e.mu.Lock()
	now := e.now()
	poolID := e.poolOf(model)
	g, _ := e.effectivePoolLocked(poolID)
	queueOn := g.QueueTimeout > 0

	e.expireLocked(now)
	e.updateTurnsLocked(poolID, now) // before the new request makes its user active
	e.nextReqID++
	w := &queueWaiter{
		id:        e.nextReqID,
		userID:    userID,
		userName:  e.cfg.Users[userID].Name,
		clientID:  clientID,
		model:     model,
		queuedAt:  now,
		timeoutAt: now.Add(g.QueueTimeout),
		cancel:    cancel,
		opts:      opts,
		canWait:   canWait && queueOn,
		ch:        make(chan admitResult, 1),
	}

	if !queueOn {
		defer e.mu.Unlock()
		if dec, denied := e.checkPolicyLocked(poolID, w, now); denied {
			return dec, nil
		}
		// Without a queue only the cap applies, and the upstream decides about memory.
		if g.MaxConcurrentRequests > 0 && !opts.ExemptConcurrency &&
			e.countedActiveInPoolLocked(poolID) >= g.MaxConcurrentRequests {
			return e.busyDecisionLocked(poolID, WaitForSlot, now), nil
		}

		return e.startLocked(poolID, w, now)
	}

	return e.enqueueAndWait(ctx, poolID, w, now)
}

// enqueueAndWait must be called with e.mu held, and releases it.
func (e *Engine) enqueueAndWait(ctx context.Context, poolID string, w *queueWaiter, now time.Time) (Decision, *Lease) {
	e.insertWaiterLocked(poolID, w)
	e.dispatchLocked(poolID, now)

	select {
	case res := <-w.ch:
		e.mu.Unlock()

		return res.dec, res.lease
	default:
	}

	if !w.canWait || len(e.waiters[poolID]) > maxQueuedRequests || e.queuedBodyBytes > maxQueuedBodyBytes {
		e.removeWaiterLocked(poolID, w)
		e.dispatchLocked(poolID, now)
		dec := e.busyDecisionLocked(poolID, w.reason, now)
		e.mu.Unlock()

		return dec, nil
	}
	e.mu.Unlock()

	timer := time.NewTimer(w.timeoutAt.Sub(now))
	defer timer.Stop()

	select {
	case res := <-w.ch:
		return res.dec, res.lease
	case <-ctx.Done():
	case <-timer.C:
	}

	e.mu.Lock()
	if !e.removeWaiterLocked(poolID, w) {
		e.mu.Unlock()
		res := <-w.ch
		if ctx.Err() == nil {
			return res.dec, res.lease
		}
		res.lease.ReleaseUnserved()

		return ClientCanceled(), nil
	}
	defer e.mu.Unlock()

	now = e.now()
	e.dispatchLocked(poolID, now) // other requests may have waited behind this one
	if ctx.Err() != nil {
		return ClientCanceled(), nil
	}

	return e.busyDecisionLocked(poolID, w.reason, now), nil
}

// ClientCanceled is the denial of a request whose client disconnected before the request started.
func ClientCanceled() Decision {
	return Decision{
		HTTPStatus: 499,
		Reason:     "client_canceled",
		Message:    "Client disconnected while queued",
	}
}

// CanRequeue reports whether the request can go back into the queue after the upstream rejected it.
func (l *Lease) CanRequeue() bool {
	if l == nil || !l.waiter.canWait || l.waiter.runAlone {
		return false
	}
	e := l.engine
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.now().Before(l.waiter.timeoutAt) &&
		len(e.waiters[l.req.poolID]) < maxQueuedRequests &&
		e.queuedBodyBytes+int64(l.waiter.opts.BodyBytes) <= maxQueuedBodyBytes
}

// Requeue releases the lease and puts the request back into the queue with its original position and deadline.
// It then starts only when nothing else runs in the pool.
func (l *Lease) Requeue(ctx context.Context) (Decision, *Lease) {
	if !l.markReleased() {
		return ClientCanceled(), nil
	}

	e := l.engine
	e.mu.Lock()
	now := e.now()
	e.finishLocked(l.req, now, false)

	w := *l.waiter
	w.runAlone = true
	w.ch = make(chan admitResult, 1)

	return e.enqueueAndWait(ctx, l.req.poolID, &w, now)
}

func (e *Engine) insertWaiterLocked(poolID string, w *queueWaiter) {
	list := e.waiters[poolID]
	i, _ := slices.BinarySearchFunc(
		list,
		w.id,
		func(other *queueWaiter, id uint64) int { return cmp.Compare(other.id, id) },
	)
	e.waiters[poolID] = slices.Insert(list, i, w)
	e.queuedBodyBytes += int64(w.opts.BodyBytes)
}

func (e *Engine) removeWaiterLocked(poolID string, target *queueWaiter) bool {
	i := slices.Index(e.waiters[poolID], target)
	if i < 0 {
		return false
	}
	e.waiters[poolID] = slices.Delete(e.waiters[poolID], i, i+1)
	if len(e.waiters[poolID]) == 0 {
		delete(e.waiters, poolID)
	}
	e.queuedBodyBytes -= int64(target.opts.BodyBytes)
	e.lastRequestAt[poolUserKey{pool: poolID, user: target.userID}] = e.now()

	return true
}

// RequestCanceled is the denial of a request canceled by an administrator or the member portal.
func RequestCanceled(canceledBy string) Decision {
	msg := "Request canceled by administrator"
	if canceledBy != "" {
		msg = "Request canceled in the member portal"
	}

	return Decision{
		HTTPStatus: http.StatusServiceUnavailable,
		Reason:     "request_canceled",
		Message:    msg,
		NoRetry:    true,
	}
}
