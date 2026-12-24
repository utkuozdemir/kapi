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
	maxQueuedBodyBytes    int64 = 64 << 20 // 64 MiB, for all groups together
	maxQueuedRequests           = 32       // Per group. The queue timeout keeps the queue short, this only bounds bursts.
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
	memory    modelRef
	queuedAt  time.Time
	waitStart time.Time     // Start of the current queue wait segment.
	waitTotal time.Duration // Finished wait segments, accumulated when a rejected attempt goes back into the queue.
	waited    bool          // Set only when the request actually stays in the queue instead of starting at once.
	timeoutAt time.Time
	cancel    context.CancelFunc
	opts      AdmitOptions
	canWait   bool
	runAlone  bool // the upstream rejected the first attempt, so nothing else can run beside this one
	reason    WaitReason
	ch        chan admitResult
}

func (e *Engine) recordGroupDurationLocked(groupID string, elapsed float64) {
	if elapsed <= 0 {
		return
	}
	sample := min(max(elapsed, ewmaMinSampleSecs), ewmaMaxSampleSecs)
	ew := e.groupEWMA[groupID]
	if ew == nil {
		e.groupEWMA[groupID] = &ewmaDuration{value: sample, samples: 1}
		return
	}
	ew.value = ewmaAlpha*sample + (1-ewmaAlpha)*ew.value
	ew.samples++
}

func (e *Engine) busyDecisionLocked(groupID string, waitedFor WaitReason, now time.Time) Decision {
	secs := nextCapacityRetryAfterSecs()
	if ew := e.groupEWMA[groupID]; ew != nil && ew.samples >= ewmaMinSamples {
		bestRemaining := 0.0
		found := false
		for _, req := range e.active {
			if req.exemptConcurrency || req.groupID != groupID {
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
		Reason:            "server_busy",
		Message:           fmt.Sprintf("%s %s, retry in %ds", e.groupTargetLabelLocked(groupID), cause, secs),
		RetryAfterSeconds: secs,
		ConcurrencyLimit:  e.groupMaxConcurrentLocked(groupID),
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
func (e *Engine) CheckTokenCount(userID, clientID, model, upstream string) Decision {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := e.now()
	e.expireLocked(now)
	groupID := e.resolveAdmitGroupLocked(model, AdmitOptions{Upstream: upstream})
	w := &queueWaiter{userID: userID, clientID: clientID, model: model}
	if dec, denied := e.checkPolicyLocked(groupID, w, now); denied {
		return dec
	}

	if state := e.modelStateLocked(upstream, model); state != "" && state != ModelStateLoaded {
		return Decision{
			HTTPStatus: http.StatusServiceUnavailable,
			Reason:     "server_busy",
			Message:    fmt.Sprintf("Tokens cannot be counted while model %q is not loaded", model),
			NoRetry:    true,
		}
	}

	return Decision{Allowed: true}
}

// AdmitWait starts a request when the policy allows it, or denies it. When the model does not fit into memory or
// all slots are taken, it waits in the queue of the group until the request can start, the queue timeout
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
	groupID := e.resolveAdmitGroupLocked(model, opts)
	g, _ := e.effectiveGroupLocked(groupID)
	queueOn := g.QueueTimeout > 0

	upstream := opts.Upstream
	if upstream == "" {
		upstream = e.modelUpstreams[model]
	}
	e.expireLocked(now)
	e.updateTurnsLocked(groupID, now) // before the new request makes its user active
	e.nextReqID++
	w := &queueWaiter{
		id:        e.nextReqID,
		userID:    userID,
		userName:  e.cfg.Users[userID].Name,
		clientID:  clientID,
		model:     model,
		memory:    modelRef{upstream: upstream, model: model},
		queuedAt:  now,
		waitStart: now,
		timeoutAt: now.Add(g.QueueTimeout),
		cancel:    cancel,
		opts:      opts,
		canWait:   canWait && queueOn,
		ch:        make(chan admitResult, 1),
	}

	if !queueOn {
		defer e.mu.Unlock()
		if dec, denied := e.checkPolicyLocked(groupID, w, now); denied {
			return dec, nil
		}
		// Without a queue only the cap applies, and the upstream decides about memory.
		if g.MaxConcurrentRequests > 0 && !opts.ExemptConcurrency &&
			e.countedActiveInGroupLocked(groupID) >= g.MaxConcurrentRequests {
			return e.busyDecisionLocked(groupID, WaitForSlot, now), nil
		}

		return e.startLocked(groupID, w, now)
	}

	return e.enqueueAndWait(ctx, groupID, w, now)
}

// enqueueAndWait must be called with e.mu held, and releases it.
func (e *Engine) enqueueAndWait(ctx context.Context, groupID string, w *queueWaiter, now time.Time) (Decision, *Lease) {
	e.insertWaiterLocked(groupID, w)
	e.dispatchLocked(groupID, now)

	select {
	case res := <-w.ch:
		e.mu.Unlock()

		return res.dec, res.lease
	default:
	}

	if !w.canWait || len(e.waiters[groupID]) > maxQueuedRequests || e.queuedBodyBytes > maxQueuedBodyBytes {
		e.removeWaiterLocked(groupID, w)
		e.dispatchLocked(groupID, now)
		dec := e.busyDecisionLocked(groupID, w.reason, now)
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
	if !e.removeWaiterLocked(groupID, w) {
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
	e.dispatchLocked(groupID, now) // other requests may have waited behind this one
	if ctx.Err() != nil {
		return ClientCanceled(), nil
	}

	return e.busyDecisionLocked(groupID, w.reason, now), nil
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
		len(e.waiters[l.req.groupID]) < maxQueuedRequests &&
		e.queuedBodyBytes+int64(l.waiter.opts.BodyBytes) <= maxQueuedBodyBytes
}

// Requeue releases the lease and puts the request back into the queue with its original position and deadline.
// It then starts only when nothing else runs in the group.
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
	if w.waited { // End the segment at admission, not at requeue, so the upstream attempt is not counted.
		if seg := l.startedAt.Sub(w.waitStart); seg > 0 {
			w.waitTotal += seg
		}
	}
	w.waitStart = now // A new segment. queuedAt and timeoutAt keep the original position and deadline.
	w.ch = make(chan admitResult, 1)

	return e.enqueueAndWait(ctx, l.req.groupID, &w, now)
}

func (e *Engine) insertWaiterLocked(groupID string, w *queueWaiter) {
	list := e.waiters[groupID]
	i, _ := slices.BinarySearchFunc(
		list,
		w.id,
		func(other *queueWaiter, id uint64) int { return cmp.Compare(other.id, id) },
	)
	e.waiters[groupID] = slices.Insert(list, i, w)
	e.queuedBodyBytes += int64(w.opts.BodyBytes)
}

func (e *Engine) removeWaiterLocked(groupID string, target *queueWaiter) bool {
	i := slices.Index(e.waiters[groupID], target)
	if i < 0 {
		return false
	}
	e.waiters[groupID] = slices.Delete(e.waiters[groupID], i, i+1)
	if len(e.waiters[groupID]) == 0 {
		delete(e.waiters, groupID)
	}
	e.queuedBodyBytes -= int64(target.opts.BodyBytes)
	e.lastRequestAt[groupUserKey{group: groupID, user: target.userID}] = e.now()

	return true
}

func requestAbortedDecision(canceledBy string) Decision {
	msg := "Request canceled by administrator"
	if canceledBy != "" {
		msg = "Request canceled in the member portal"
	}

	return Decision{
		HTTPStatus: http.StatusServiceUnavailable,
		Reason:     "request_aborted",
		Message:    msg,
		NoRetry:    true,
	}
}
