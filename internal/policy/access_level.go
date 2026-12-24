package policy

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
)

// AccessLevel is the level of access which a User has in a Pool.
type AccessLevel string

const (
	AccessLevelLow       AccessLevel = "low"
	AccessLevelNormal    AccessLevel = "normal"
	AccessLevelHigh      AccessLevel = "high"
	AccessLevelTop       AccessLevel = "top"
	AccessLevelExclusive AccessLevel = "exclusive"
)

const (
	// DefaultAccessLevelDuration is used when an admin sets a level above normal without a duration.
	DefaultAccessLevelDuration = 2 * time.Hour

	// AccessLevelIdleTimeout is how long a level above normal lasts after the last request of the User.
	AccessLevelIdleTimeout = 15 * time.Minute

	// Indefinitely is the duration of a high or top level which stays until an admin changes it.
	Indefinitely time.Duration = -1
)

// ErrInvalidAccessLevel is returned when an access level or its duration is invalid.
var ErrInvalidAccessLevel = errors.New("invalid access level")

var accessLevels = []AccessLevel{
	AccessLevelLow, AccessLevelNormal, AccessLevelHigh, AccessLevelTop, AccessLevelExclusive,
}

// rank orders the levels, a higher one goes first.
func (l AccessLevel) rank() int { return slices.Index(accessLevels, l) }

// Above reports whether requests of this level go before those of the other one.
func (l AccessLevel) Above(other AccessLevel) bool { return l.rank() > other.rank() }

func (l AccessLevel) aboveNormal() bool { return l.Above(AccessLevelNormal) }

// UserAccessLevel stores the level of one User in one Pool. Users without an entry have normal access.
type UserAccessLevel struct {
	Level AccessLevel `yaml:"level"`
	Until time.Time   `yaml:"until,omitempty"` // zero when only an admin ends the level
}

// AccessLevelStatus describes a User whose access to a Pool is not normal.
type AccessLevelStatus struct {
	UserID   string
	UserName string
	Level    AccessLevel
	Until    time.Time // the latest possible end, zero when only an admin ends the level
}

type poolUserKey struct {
	pool string
	user string
}

// SetAccessLevel sets the level of a User in a Pool. Only one User per Pool can have exclusive access, so the
// previous one goes back to normal. Levels above normal end after the duration, where 0 means
// DefaultAccessLevelDuration. High and top can also last Indefinitely.
func (e *Engine) SetAccessLevel(poolID, userID string, level AccessLevel, duration time.Duration) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.poolMap[poolID]; !ok {
		return fmt.Errorf("%w %q", ErrPoolNotFound, poolID)
	}
	if _, ok := e.cfg.Users[userID]; !ok {
		return fmt.Errorf("%w %q", ErrUnknownUser, userID)
	}
	if level.rank() < 0 {
		return fmt.Errorf("%w %q: must be one of %q", ErrInvalidAccessLevel, level, accessLevels)
	}
	if duration != 0 && !level.aboveNormal() {
		return fmt.Errorf("%w: only levels above normal can have a duration", ErrInvalidAccessLevel)
	}
	if duration == Indefinitely && level == AccessLevelExclusive {
		return fmt.Errorf("%w: exclusive access must have an end", ErrInvalidAccessLevel)
	}
	if duration < 0 && duration != Indefinitely {
		return fmt.Errorf("%w: the duration must not be negative", ErrInvalidAccessLevel)
	}

	now := e.now()
	e.expireLocked(now)
	e.updateTurnsLocked(poolID, now) // with the current level, so that a higher one keeps no old models
	if level.aboveNormal() {
		if blocked, _ := e.isUserBlockedLocked(userID, now); blocked {
			return fmt.Errorf("%w: user %q is paused", ErrInvalidAccessLevel, userID)
		}
	}

	next := maps.Clone(e.state.AccessLevels[poolID])
	if next == nil {
		next = make(map[string]UserAccessLevel)
	}
	if level == AccessLevelExclusive {
		maps.DeleteFunc(next, func(_ string, al UserAccessLevel) bool { return al.Level == AccessLevelExclusive })
	}
	delete(next, userID)
	switch {
	case level.aboveNormal() && duration != Indefinitely:
		next[userID] = UserAccessLevel{Level: level, Until: now.Add(cmp.Or(duration, DefaultAccessLevelDuration))}
	case level != AccessLevelNormal:
		next[userID] = UserAccessLevel{Level: level}
	}

	prev := e.state.AccessLevels
	e.state.AccessLevels = maps.Clone(prev)
	if e.state.AccessLevels == nil {
		e.state.AccessLevels = make(map[string]map[string]UserAccessLevel)
	}
	e.state.AccessLevels[poolID] = next
	if err := e.saveStateLocked(); err != nil {
		e.state.AccessLevels = prev

		return err
	}

	e.lastRequestAt[poolUserKey{pool: poolID, user: userID}] = now
	e.dispatchLocked(poolID, now)

	return nil
}

// dropAccessLevelsLocked removes the matching levels and returns the previous levels for a rollback.
func (e *Engine) dropAccessLevelsLocked(
	drop func(poolID, userID string, al UserAccessLevel) bool,
) map[string]map[string]UserAccessLevel {
	prev := e.state.AccessLevels
	next := make(map[string]map[string]UserAccessLevel, len(prev))
	for gid, levels := range prev {
		next[gid] = maps.Clone(levels)
		maps.DeleteFunc(next[gid], func(uid string, al UserAccessLevel) bool { return drop(gid, uid, al) })
	}
	e.state.AccessLevels = next

	return prev
}

func (e *Engine) reconcileAccessLevels() []string {
	var warnings []string
	now := e.now()
	exclusive := make(map[string]bool)
	e.dropAccessLevelsLocked(func(gid, uid string, al UserAccessLevel) bool {
		_, knownPool := e.poolMap[gid]
		_, knownUser := e.cfg.Users[uid]
		if !knownPool || !knownUser || al.Level.rank() < 0 ||
			(al.Level == AccessLevelExclusive && al.Until.IsZero()) ||
			(al.Level == AccessLevelExclusive && exclusive[gid]) {
			warnings = append(warnings,
				fmt.Sprintf("ignoring invalid state.yaml access level of user %q in pool %q", uid, gid))

			return true
		}
		exclusive[gid] = exclusive[gid] || al.Level == AccessLevelExclusive
		e.lastRequestAt[poolUserKey{pool: gid, user: uid}] = now

		return false
	})
	slices.Sort(warnings)

	return warnings
}

// expireAccessLevelsLocked also saves the state, so that an ended level does not come back after a restart.
func (e *Engine) expireAccessLevelsLocked(now time.Time) {
	expired := func(gid, uid string, al UserAccessLevel) bool {
		end := e.accessLevelEndLocked(gid, uid, al)

		return !end.IsZero() && !now.Before(end)
	}
	for gid, levels := range e.state.AccessLevels {
		for uid, al := range levels {
			if expired(gid, uid, al) {
				e.dropAccessLevelsLocked(expired)
				_ = e.saveStateLocked()

				return
			}
		}
	}
}

// accessLevelEndLocked returns when a level ends if the User sends no further request, or zero when only an admin
// ends it.
func (e *Engine) accessLevelEndLocked(poolID, userID string, al UserAccessLevel) time.Time {
	if al.Until.IsZero() || e.hasRequestsLocked(poolID, userID) {
		return al.Until
	}
	idleEnd := e.lastRequestAt[poolUserKey{pool: poolID, user: userID}].Add(AccessLevelIdleTimeout)
	if idleEnd.Before(al.Until) {
		return idleEnd
	}

	return al.Until
}

// accessLevelStatusesLocked returns the users whose access is not normal, the highest level first.
func (e *Engine) accessLevelStatusesLocked(poolID string) []AccessLevelStatus {
	out := make([]AccessLevelStatus, 0, len(e.state.AccessLevels[poolID]))
	for uid, al := range e.state.AccessLevels[poolID] {
		out = append(out, AccessLevelStatus{
			UserID: uid, UserName: e.cfg.Users[uid].Name, Level: al.Level, Until: al.Until,
		})
	}
	slices.SortFunc(out, func(a, b AccessLevelStatus) int {
		return cmp.Or(cmp.Compare(b.Level.rank(), a.Level.rank()), cmp.Compare(a.UserID, b.UserID))
	})

	return out
}

func (e *Engine) hasRequestsLocked(poolID, userID string) bool {
	for _, req := range e.active {
		if req.poolID == poolID && req.userID == userID {
			return true
		}
	}

	return slices.ContainsFunc(e.waiters[poolID], func(w *queueWaiter) bool { return w.userID == userID })
}

// userLevelLocked returns the level of a User in a Pool.
func (e *Engine) userLevelLocked(poolID, userID string) AccessLevel {
	return cmp.Or(e.state.AccessLevels[poolID][userID].Level, AccessLevelNormal)
}

// exclusiveUserLocked returns the User who has exclusive access to a Pool, or an empty string.
func (e *Engine) exclusiveUserLocked(poolID string) string {
	for uid, al := range e.state.AccessLevels[poolID] {
		if al.Level == AccessLevelExclusive {
			return uid
		}
	}

	return ""
}

// exclusiveOfOtherLocked returns who has the exclusive access which keeps the requests of a User from starting,
// and when it ends if that User sends no further request.
func (e *Engine) exclusiveOfOtherLocked(poolID, userID string) (holder string, endsAt time.Time, ok bool) {
	holder = e.exclusiveUserLocked(poolID)
	if holder == "" || holder == userID {
		return "", time.Time{}, false
	}

	return holder, e.accessLevelEndLocked(poolID, holder, e.state.AccessLevels[poolID][holder]), true
}
