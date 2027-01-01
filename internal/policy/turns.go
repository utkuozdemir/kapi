package policy

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/utkuozdemir/kapi/internal/config"
)

const (
	// recentUse is how long a finished request still counts, because agents make short pauses between requests.
	recentUse = 10 * time.Second

	// ownRecentUse is the same against other requests of the same user. Without it, two agents of one user would
	// replace each other's model after every request.
	ownRecentUse = 2 * time.Second

	// memoryShare is the share of the memory limit which models can fill. The rest is for the context of the requests.
	memoryShare = 0.9
)

// WaitReason tells why a request waits in the queue.
type WaitReason string

const (
	WaitForMemory    WaitReason = "memory"
	WaitForSlot      WaitReason = "slot"
	WaitForExclusive WaitReason = "exclusive"
)

// BlockerState tells why the model of a Blocker keeps a request waiting.
type BlockerState string

const (
	BlockerRunning BlockerState = "running" // a request for the model is running
	BlockerRecent  BlockerState = "recent"  // the last request ended a short time ago, and another one can follow
	BlockerKept    BlockerState = "kept"    // idle, but the user has a higher access level
	BlockerNext    BlockerState = "next"    // the request of the user is before this one, and needs the memory
)

// Blocker is a user and their model for which a request waits for memory.
type Blocker struct {
	UserID   string
	UserName string
	Model    string
	State    BlockerState
}

type userModel struct {
	user  string
	model string
}

// turn is the time in which the models of a user stay in memory although a request of another user waits for it.
type turn struct {
	user      string // empty when nobody has the turn
	startedAt time.Time
	protected bool // the user waited for too long, so this turn holds against higher access levels too
}

// userHistory is what the order of the queue needs to know about a user.
type userHistory struct {
	turnSeq  uint64 // 0 before the first turn
	turnAt   time.Time
	startSeq uint64 // of the last request which counted against the concurrency cap
	startAt  time.Time
}

type poolTurns struct {
	turn         turn
	seq          uint64
	users        map[string]userHistory
	recentModels map[userModel]time.Time // when the last request of the user for the model ended
	recentSlots  map[string]time.Time    // the same for requests which counted against the concurrency cap
	timer        *time.Timer
}

func (e *Engine) poolTurnsLocked(poolID string) *poolTurns {
	t := e.turns[poolID]
	if t == nil {
		t = &poolTurns{
			users:        make(map[string]userHistory),
			recentModels: make(map[userModel]time.Time),
			recentSlots:  make(map[string]time.Time),
		}
		e.turns[poolID] = t
	}

	return t
}

func (t *poolTurns) give(userID string, protected bool, now time.Time) {
	t.seq++
	h := t.users[userID]
	h.turnSeq, h.turnAt = t.seq, now
	t.users[userID] = h
	t.turn = turn{user: userID, startedAt: now, protected: protected}
}

func (t *poolTurns) recordStart(userID string, now time.Time) {
	t.seq++
	h := t.users[userID]
	h.startSeq, h.startAt = t.seq, now
	t.users[userID] = h
}

// updateTurnsLocked forgets the pauses which are over, and ends the turn of a user who has stopped.
func (e *Engine) updateTurnsLocked(poolID string, now time.Time) *poolTurns {
	t := e.poolTurnsLocked(poolID)
	for k, at := range t.recentModels {
		keepFor := recentUse
		if e.userLevelLocked(poolID, k.user).aboveNormal() {
			keepFor = AccessLevelIdleTimeout
		}
		if now.Sub(at) >= keepFor {
			delete(t.recentModels, k)
		}
	}
	for u, at := range t.recentSlots {
		if now.Sub(at) >= recentUse {
			delete(t.recentSlots, u)
		}
	}

	if u := t.turn.user; u != "" {
		_, _, excluded := e.exclusiveOfOtherLocked(poolID, u)
		if excluded || (!e.hasRequestsLocked(poolID, u) && !t.paused(u, now)) {
			t.turn = turn{}
		}
	}

	return t
}

// paused reports whether the last request of the user ended a short time ago.
func (t *poolTurns) paused(userID string, now time.Time) bool {
	for k, at := range t.recentModels {
		if k.user == userID && now.Sub(at) < recentUse {
			return true
		}
	}

	return false
}

func (e *Engine) modelSizeLocked(m string) int64 {
	if size := e.cfg.Models[m].Memory; size > 0 {
		return int64(size)
	}

	return e.modelSizes[m]
}

// fitsLocked reports whether a model fits into memory beside the others. The limit of the pool and the limit which
// the upstream reports both apply.
func (e *Engine) fitsLocked(poolID, model string, others map[string]bool) bool {
	upstreamID, _ := config.SplitModelID(model)
	onSameUpstream := func(m string) bool {
		id, _ := config.SplitModelID(m)

		return id == upstreamID
	}

	return e.fitsLimitLocked(int64(e.poolMap[poolID].Memory), model, others, func(string) bool { return true }) &&
		e.fitsLimitLocked(e.memoryLimits[upstreamID], model, others, onSameUpstream)
}

// fitsLimitLocked checks one limit against the models which it applies to. When the size of the model or the limit
// is unknown, the model fits, because then only the upstream can decide. A model which is alone always fits.
func (e *Engine) fitsLimitLocked(limit int64, model string, others map[string]bool, applies func(string) bool) bool {
	total := e.modelSizeLocked(model)
	if total == 0 || limit <= 0 {
		return true
	}

	alone := true
	for m := range others {
		if m == model || !applies(m) {
			continue
		}
		if size := e.modelSizeLocked(m); size > 0 {
			alone = false
			total += size
		}
	}

	return alone || float64(total) <= memoryShare*float64(limit)
}

// schedule is the view of one pool during one dispatch.
type schedule struct {
	e       *Engine
	pool    string
	now     time.Time
	turns   *poolTurns
	maxConc int

	running    map[string]bool
	runningBy  map[string]map[string]bool
	aloneRuns  bool           // a request which the upstream rejected before is running
	slots      map[string]int // running requests which count against the cap
	slotsTotal int
	active     map[string]uint64 // active user to the ID of their oldest request
	slotUsers  map[string]bool   // active users who share the cap
}

func (e *Engine) newScheduleLocked(poolID string, now time.Time) *schedule {
	s := &schedule{
		e:         e,
		pool:      poolID,
		now:       now,
		turns:     e.updateTurnsLocked(poolID, now),
		maxConc:   e.poolMaxConcurrentLocked(poolID),
		running:   make(map[string]bool),
		runningBy: make(map[string]map[string]bool),
		slots:     make(map[string]int),
		active:    make(map[string]uint64),
		slotUsers: make(map[string]bool),
	}

	addActive := func(user string, id uint64, countsForCap bool) {
		if old, ok := s.active[user]; !ok || id < old {
			s.active[user] = id
		}
		if countsForCap {
			s.slotUsers[user] = true
		}
	}

	for _, req := range e.active {
		if req.poolID != poolID {
			continue
		}
		s.running[req.model] = true
		if s.runningBy[req.userID] == nil {
			s.runningBy[req.userID] = make(map[string]bool)
		}
		s.runningBy[req.userID][req.model] = true
		s.aloneRuns = s.aloneRuns || req.runAlone
		if !req.exemptConcurrency {
			s.slots[req.userID]++
			s.slotsTotal++
		}
		addActive(req.userID, req.id, !req.exemptConcurrency)
	}
	for _, w := range e.waiters[poolID] {
		if _, _, excluded := e.exclusiveOfOtherLocked(poolID, w.userID); !excluded {
			addActive(w.userID, w.id, !w.opts.ExemptConcurrency)
		}
	}
	for k, at := range s.turns.recentModels {
		if now.Sub(at) < recentUse {
			addActive(k.user, math.MaxUint64, false)
		}
	}
	for u := range s.turns.recentSlots {
		addActive(u, math.MaxUint64, true)
	}

	return s
}

func (s *schedule) level(userID string) int { return s.e.userLevelLocked(s.pool, userID).rank() }

// inUseFor returns the models which a request of the user must fit beside, each with the highest level of its
// users. A model also stays in use during the pause between two requests, and against lower levels for longer.
func (s *schedule) inUseFor(userID string) map[string]int {
	inUse := make(map[string]int, len(s.running)+len(s.turns.recentModels))
	add := func(user string, m string) {
		if old, ok := inUse[m]; !ok || s.level(user) > old {
			inUse[m] = s.level(user)
		}
	}
	for user, models := range s.runningBy {
		for m := range models {
			add(user, m)
		}
	}
	for k := range s.turns.recentModels {
		if s.recentAgainst(k, userID) != "" {
			add(k.user, k.model)
		}
	}

	return inUse
}

// recentAgainst returns why a model without a running request still counts as in use for another request, or
// nothing when it does not.
func (s *schedule) recentAgainst(k userModel, userID string) BlockerState {
	pause := recentUse
	if k.user == userID {
		pause = ownRecentUse
	}
	switch {
	case s.level(k.user) > s.level(userID) && s.e.userLevelLocked(s.pool, k.user).aboveNormal():
		return BlockerKept
	case s.now.Sub(s.turns.recentModels[k]) < pause:
		return BlockerRecent
	default:
		return ""
	}
}

// explainWaits records for what the requests wait which stay in the queue.
func (s *schedule) explainWaits(first *head) {
	for _, w := range s.e.waiters[s.pool] {
		w.blockers, w.goesFirstAt = nil, time.Time{}
		switch w.reason {
		case WaitForMemory:
			w.blockers = s.explain(w, first)
			w.goesFirstAt = w.overdueAt(s.turns.users[w.userID].turnAt)
		case WaitForSlot:
			w.goesFirstAt = w.overdueAt(s.turns.users[w.userID].startAt)
		case WaitForExclusive:
		}
		if !w.goesFirstAt.Before(w.timeoutAt) {
			w.goesFirstAt = time.Time{} // the request fails before
		}
	}
}

// explain returns for what a request waits which does not get memory now.
func (s *schedule) explain(w *queueWaiter, first *head) []Blocker {
	var leave map[string]bool
	switch {
	case s.aloneRuns:
		leave = s.running
	case first != nil && w == first.queueWaiter:
		leave = first.leave
	default:
		if inUse := s.inUseFor(w.userID); !s.fitsNow(w, inUse) {
			leave = s.blockers(w, inUse)
		}
	}

	var out []Blocker
	add := func(userID, model string, state BlockerState) {
		out = append(out, Blocker{
			UserID: userID, UserName: s.e.cfg.Users[userID].Name, Model: model, State: state,
		})
	}
	for user, models := range s.runningBy {
		for m := range models {
			if leave[m] {
				add(user, m, BlockerRunning)
			}
		}
	}
	for k := range s.turns.recentModels {
		if state := s.recentAgainst(k, w.userID); state != "" && leave[k.model] && !s.running[k.model] {
			add(k.user, k.model, state)
		}
	}
	slices.SortFunc(out, func(a, b Blocker) int {
		return cmp.Or(cmp.Compare(a.Model, b.Model), cmp.Compare(a.UserID, b.UserID))
	})
	if first != nil && w != first.queueWaiter && !s.fitsBesideHead(w, first) {
		add(first.userID, first.model, BlockerNext)
	}

	return out
}

func keys[V any](models map[string]V) map[string]bool {
	out := make(map[string]bool, len(models))
	for m := range models {
		out[m] = true
	}

	return out
}

func (s *schedule) fitsNow(w *queueWaiter, inUse map[string]int) bool {
	if w.runAlone {
		return len(inUse) == 0
	}

	return s.running[w.model] || s.e.fitsLocked(s.pool, w.model, keys(inUse))
}

// blockers returns those of the models in use which have to leave before the waiting request can start. Models
// of higher levels stay when possible, and then as many as possible.
func (s *schedule) blockers(w *queueWaiter, inUse map[string]int) map[string]bool {
	if w.runAlone {
		return keys(inUse)
	}

	leave := make(map[string]bool)
	keep := map[string]bool{w.model: true}
	for _, m := range slices.SortedFunc(maps.Keys(inUse), func(a, b string) int {
		return cmp.Or(
			cmp.Compare(inUse[b], inUse[a]),
			cmp.Compare(s.e.modelSizeLocked(a), s.e.modelSizeLocked(b)),
			cmp.Compare(a, b),
		)
	}) {
		if s.e.fitsLocked(s.pool, m, keep) {
			keep[m] = true
		} else {
			leave[m] = true
		}
	}

	return leave
}

// overdueAt returns when a waiting request goes before higher access levels: after half of the queue timeout.
// The time starts again when the user gets something, so that a user with many requests gets one after another.
// A request which the upstream rejected got nothing.
func (w *queueWaiter) overdueAt(served time.Time) time.Time {
	since := w.queuedAt
	if served.After(since) && !w.runAlone {
		since = served
	}

	return since.Add(w.timeoutAt.Sub(w.queuedAt) / 2)
}

func (s *schedule) turnOverdue(w *queueWaiter) bool {
	return !s.now.Before(w.overdueAt(s.turns.users[w.userID].turnAt))
}

func (s *schedule) slotOverdue(w *queueWaiter) bool {
	return !s.now.Before(w.overdueAt(s.turns.users[w.userID].startAt))
}

// turnRunsAgainst reports whether the current turn keeps users of the given level from getting the next one.
func (s *schedule) turnRunsAgainst(level int) bool {
	t := s.turns.turn

	return t.user != "" && s.now.Sub(t.startedAt) < s.e.poolMap[s.pool].TurnDuration &&
		(t.protected || s.level(t.user) >= level)
}

// head is the request which gets the next turn.
type head struct {
	*queueWaiter

	overdue bool
	leave   map[string]bool // running models which have to finish first
}

// blockedRequest is a request which does not fit into memory.
type blockedRequest struct {
	*queueWaiter

	overdue bool
	leave   map[string]bool // models in use which have to leave
	level   int             // the highest level of their users
}

// splitByMemory returns the requests of each user which do not fit into memory, and those which do.
func (s *schedule) splitByMemory(waiters []*queueWaiter) (
	blocked map[string][]blockedRequest, fitting map[string][]*queueWaiter,
) {
	blocked = make(map[string][]blockedRequest)
	fitting = make(map[string][]*queueWaiter)
	for _, w := range waiters {
		inUse := s.inUseFor(w.userID)
		if s.fitsNow(w, inUse) {
			fitting[w.userID] = append(fitting[w.userID], w)

			continue
		}
		b := blockedRequest{queueWaiter: w, overdue: s.turnOverdue(w), leave: s.blockers(w, inUse)}
		for m := range b.leave {
			b.level = max(b.level, inUse[m])
		}
		blocked[w.userID] = append(blocked[w.userID], b)
	}

	return blocked, fitting
}

// uses reports whether the user has one of the models in use.
func (s *schedule) uses(userID string, models map[string]bool) bool {
	for m := range models {
		at, ok := s.turns.recentModels[userModel{user: userID, model: m}]
		if s.runningBy[userID][m] || (ok && s.now.Sub(at) < recentUse) {
			return true
		}
	}

	return false
}

// next returns the request which gets the next turn, or nil when the current turn is not over or when nobody
// waits for memory. It can pass the turn to a user whose models are already in use.
func (s *schedule) next(waiters []*queueWaiter) *head {
	blocked, fitting := s.splitByMemory(waiters)
	if len(blocked) == 0 {
		return nil
	}

	var earlier []*queueWaiter // requests of the previous users, which wait only for a slot
	users := s.turnOrder(blocked)
	for i, u := range users {
		first, reserved := s.firstOf(blocked[u], earlier)
		if first != nil || reserved {
			return first
		}
		if len(blocked[u]) == 0 && s.passTurn(u, users[i+1:], blocked) {
			return nil
		}
		for _, w := range fitting[u] {
			if s.hasShare(w) {
				earlier = append(earlier, w)
			}
		}
	}

	return nil
}

// firstOf returns the request which gets the next turn, out of the requests of one user. When the current turn has
// to end first and nobody else can get the next one, reserved is true.
func (s *schedule) firstOf(requests []blockedRequest, earlier []*queueWaiter) (first *head, reserved bool) {
	for _, b := range requests {
		level := s.level(b.userID)
		if (b.level > level && !b.overdue) || !s.hasShare(b.queueWaiter) {
			continue
		}
		against := level
		switch {
		case b.overdue:
			against = AccessLevelLow.rank() // waits for the end of every turn
		case b.level < level:
			against = math.MaxInt // waits only for a protected turn
		}
		// A request which the upstream rejected continues the turn which started with it.
		if s.turnRunsAgainst(against) && (!b.runAlone || b.userID != s.turns.turn.user) {
			if b.overdue {
				return nil, true
			}

			continue
		}

		leave := maps.Clone(b.leave)
		maps.DeleteFunc(leave, func(m string, _ bool) bool { return !s.running[m] })
		first = &head{queueWaiter: b.queueWaiter, overdue: b.overdue, leave: leave}
		if b.overdue ||
			!slices.ContainsFunc(earlier, func(w *queueWaiter) bool { return !s.fitsBesideHead(w, first) }) {
			return first, false
		}
	}

	return nil, false
}

// passTurn gives the next turn to a user whose models are in use, when a later user of the same level would replace
// them.
func (s *schedule) passTurn(userID string, later []string, blocked map[string][]blockedRequest) bool {
	level := s.level(userID)
	if userID == s.turns.turn.user || s.turnRunsAgainst(level) {
		return false
	}
	for _, other := range later {
		if s.level(other) == level && slices.ContainsFunc(blocked[other], func(b blockedRequest) bool {
			return b.level <= level && s.uses(userID, b.leave)
		}) {
			s.turns.give(userID, false, s.now)

			return true
		}
	}

	return false
}

// turnOrder sorts the active users: those who waited for too long, then by level, then those with a request which
// the upstream rejected, then by their last turn.
func (s *schedule) turnOrder(blocked map[string][]blockedRequest) []string {
	overdueAt := func(u string) int64 {
		at := int64(math.MaxInt64)
		for _, b := range blocked[u] {
			if b.overdue {
				at = min(at, b.overdueAt(s.turns.users[u].turnAt).UnixNano())
			}
		}

		return at
	}
	rejected := func(u string) bool {
		return slices.ContainsFunc(blocked[u], func(b blockedRequest) bool { return b.runAlone })
	}

	return slices.SortedFunc(maps.Keys(s.active), func(a, b string) int {
		return cmp.Or(
			cmp.Compare(overdueAt(a), overdueAt(b)),
			cmp.Compare(s.level(b), s.level(a)),
			trueFirst(rejected(a), rejected(b)),
			cmp.Compare(s.turns.users[a].turnSeq, s.turns.users[b].turnSeq),
			cmp.Compare(s.active[a], s.active[b]),
			cmp.Compare(a, b),
		)
	})
}

func trueFirst(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	default:
		return 1
	}
}

// hasSlot reports whether the cap allows another request of the user.
func (s *schedule) hasSlot(w *queueWaiter) bool {
	return s.hasShare(w) && (s.maxConc <= 0 || w.opts.ExemptConcurrency || s.slotsTotal < s.maxConc)
}

// hasShare reports whether the user has less than their share of the cap in use. Users of the same or a higher
// level share it equally.
func (s *schedule) hasShare(w *queueWaiter) bool {
	if s.maxConc <= 0 || w.opts.ExemptConcurrency {
		return true
	}

	users := 1
	for u := range s.slotUsers {
		if u != w.userID && s.level(u) >= s.level(w.userID) {
			users++
		}
	}

	return s.slots[w.userID] < (s.maxConc+users-1)/users
}

// pick returns the request which starts now, or nil, and the turn which starts with it, if any. It also updates
// the reason of the requests which wait.
func (s *schedule) pick() (picked *queueWaiter, first *head) {
	var waiters []*queueWaiter
	for _, w := range s.e.waiters[s.pool] {
		w.reason = WaitForMemory
		if _, _, excluded := s.e.exclusiveOfOtherLocked(s.pool, w.userID); excluded {
			w.reason = WaitForExclusive
		} else {
			waiters = append(waiters, w)
		}
	}
	if s.aloneRuns {
		return nil, nil
	}

	first = s.next(waiters)
	isFirst := func(w *queueWaiter) bool { return first != nil && w == first.queueWaiter }
	overdue := func(w *queueWaiter) bool { return s.slotOverdue(w) || (isFirst(w) && first.overdue) }
	slices.SortStableFunc(waiters, func(a, b *queueWaiter) int {
		return cmp.Or(
			trueFirst(overdue(a), overdue(b)),
			cmp.Compare(s.level(b.userID), s.level(a.userID)),
			trueFirst(a.runAlone, b.runAlone),
			cmp.Compare(s.slots[a.userID], s.slots[b.userID]),
			cmp.Compare(s.turns.users[a.userID].startSeq, s.turns.users[b.userID].startSeq),
			cmp.Compare(a.id, b.id),
		)
	})

	for _, w := range waiters {
		if isFirst(w) {
			if len(first.leave) > 0 {
				continue
			}
		} else if (first != nil && !s.fitsBesideHead(w, first)) || !s.fitsNow(w, s.inUseFor(w.userID)) {
			continue
		}
		w.reason = WaitForSlot
		if picked == nil && s.hasSlot(w) {
			picked = w
		}
	}

	return picked, first
}

func (s *schedule) fitsBesideHead(w *queueWaiter, first *head) bool {
	if first.runAlone || w.runAlone {
		return false
	}

	staying := map[string]bool{first.model: true}
	for m := range s.running {
		if !first.leave[m] {
			staying[m] = true
		}
	}

	return !first.leave[w.model] && (staying[w.model] || s.e.fitsLocked(s.pool, w.model, staying))
}

// dispatchLocked starts every waiting request of the pool which can start now.
func (e *Engine) dispatchLocked(poolID string, now time.Time) {
	e.expireLocked(now)

	for _, w := range slices.Clone(e.waiters[poolID]) {
		dec, denied := e.checkPolicyLocked(poolID, w, now)
		if !denied && !now.Before(w.timeoutAt) {
			dec, denied = e.busyDecisionLocked(poolID, w.reason, now), true
		}
		if denied {
			e.removeWaiterLocked(poolID, w)
			w.ch <- admitResult{dec: dec}
		}
	}

	for len(e.waiters[poolID]) > 0 {
		s := e.newScheduleLocked(poolID, now)
		w, first := s.pick()
		if w == nil {
			s.explainWaits(first)

			break
		}

		if first != nil && w == first.queueWaiter {
			s.turns.give(w.userID, first.overdue, now)
		} else if first == nil && s.turns.turn.user == "" {
			s.turns.give(w.userID, false, now)
		}
		s.forgetReplacedModels(w)

		e.removeWaiterLocked(poolID, w)
		dec, lease := e.startLocked(poolID, w, now)
		w.ch <- admitResult{dec: dec, lease: lease}
	}

	e.scheduleWakeUpLocked(poolID, now)
}

// forgetReplacedModels ends the pauses of models which cannot stay in memory when the request starts. The models
// which were used last stay when possible.
func (s *schedule) forgetReplacedModels(w *queueWaiter) {
	inMemory := maps.Clone(s.running)
	inMemory[w.model] = true
	recent := s.turns.recentModels
	for _, k := range slices.SortedFunc(maps.Keys(recent), func(a, b userModel) int {
		return cmp.Or(recent[b].Compare(recent[a]), cmp.Compare(a.model, b.model))
	}) {
		if inMemory[k.model] || (!w.runAlone && s.e.fitsLocked(s.pool, k.model, inMemory)) {
			inMemory[k.model] = true
		} else {
			delete(recent, k)
		}
	}
}

// scheduleWakeUpLocked sets the timer for the next moment at which a waiting request can start without
// another request starting or ending, or at which an access level ends.
func (e *Engine) scheduleWakeUpLocked(poolID string, now time.Time) {
	if !hasKey(e.poolMap, poolID) {
		if t := e.turns[poolID]; t != nil {
			if t.timer != nil {
				t.timer.Stop()
				t.timer = nil
			}
			delete(e.turns, poolID)
		}

		return
	}

	t := e.poolTurnsLocked(poolID)
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}

	var at time.Time
	consider := func(candidate time.Time) {
		if candidate.After(now) && (at.IsZero() || candidate.Before(at)) {
			at = candidate
		}
	}
	if len(e.waiters[poolID]) > 0 {
		if t.turn.user != "" {
			consider(t.turn.startedAt.Add(e.poolMap[poolID].TurnDuration))
		}
		for _, usedAt := range t.recentModels {
			consider(usedAt.Add(recentUse))
			consider(usedAt.Add(ownRecentUse))
			consider(usedAt.Add(AccessLevelIdleTimeout))
		}
		for _, usedAt := range t.recentSlots {
			consider(usedAt.Add(recentUse))
		}
		for _, w := range e.waiters[poolID] {
			consider(w.overdueAt(t.users[w.userID].turnAt))
			consider(w.overdueAt(t.users[w.userID].startAt))
		}
	}
	for uid, al := range e.state.AccessLevels[poolID] {
		consider(e.accessLevelEndLocked(poolID, uid, al))
	}
	if at.IsZero() {
		return
	}

	t.timer = time.AfterFunc(at.Sub(now), func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.dispatchLocked(poolID, e.now())
	})
}
