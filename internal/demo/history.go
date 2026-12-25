package demo

import (
	"math/rand/v2"
	"net/http"
	"slices"
	"time"

	"github.com/utkuozdemir/kapi/internal/activity"
)

const (
	historyDays = 30
	historySeed = 2026

	recentWindow = 5 * time.Hour
	day          = 24 * time.Hour

	coldStartShare = 0.12 // share of sessions which start with a model that is not loaded
)

// weeklyActivity makes the use grow over the month, the last week comes first.
var weeklyActivity = []float64{1, 0.6, 0.4, 0.25, 0.15}

// history returns the requests of the last 30 days, oldest first.
//
// Each user gets as much active time as their part of the budgets says, so the limits and the charts agree.
func history(now time.Time) []activity.Record {
	records := make([]activity.Record, 0, ActivityCapacity)
	for i, u := range users {
		rng := rand.New(rand.NewPCG(historySeed, uint64(i))) //nolint:gosec // the same history on every start
		records = append(records, userHistory(rng, u, now)...)
	}
	slices.SortStableFunc(records, func(a, b activity.Record) int { return a.At.Compare(b.At) })

	return records
}

func userHistory(rng *rand.Rand, u user, now time.Time) []activity.Record {
	recent := seconds(u.fiveHourUsage * fiveHourLimit.Seconds())
	weekly := seconds(u.weeklyUsage * weeklyLimit.Seconds())

	recentEnd := now.Add(-time.Minute)
	if u.fiveHourUsage >= 1 {
		recentEnd = now.Add(-20 * time.Minute)
	}
	records := fillWindow(rng, u, now.Add(-recentWindow+90*time.Minute), recentEnd, recent, true)
	if u.fiveHourUsage >= 1 {
		records = append(records, refusedRequests(u, now)...)
	}

	for week, share := range weeklyActivity {
		target := seconds(weekly.Seconds() * share)
		if week == 0 {
			target -= recent
		}

		var weights [7]float64
		var sum float64
		for d := range weights {
			age := week*7 + d
			if age < u.daysAway || age >= historyDays {
				continue
			}
			weights[d] = 0.5 + rng.Float64()
			if d == 0 && week == 0 {
				weights[d] *= 0.7 // the last five hours are already filled
			}
			sum += weights[d]
		}
		if sum == 0 {
			continue
		}
		for d, weight := range weights {
			end := now.Add(-time.Duration(week*7+d) * day)
			start := end.Add(-day)
			if week == 0 && d == 0 {
				end = now.Add(-recentWindow)
			}
			records = append(records, fillWindow(rng, u, start, end, seconds(target.Seconds()*weight/sum), false)...)
		}
	}

	return records
}

// fillWindow adds sessions between start and end until they reach the passed active time.
func fillWindow(
	rng *rand.Rand, u user, start, end time.Time, activeTime time.Duration, anyHour bool,
) []activity.Record {
	var records []activity.Record
	for activeTime > 0 {
		at := start.Add(time.Duration(rng.Float64() * float64(end.Sub(start))))
		if hour := at.Hour(); !anyHour && (hour < u.firstHour || hour >= u.lastHour) && rng.Float64() > 0.04 {
			continue
		}

		s := newSession(rng, pickHabit(rng, u.habits))
		loaded := rng.Float64() > coldStartShare
		for activeTime > 0 {
			req, ok := s.next()
			if !ok {
				break
			}
			rec := toRecord(rng, u, req, at, loaded)
			loaded = true
			if rec.At.After(end) {
				break
			}
			records = append(records, rec)
			activeTime -= rec.LeaseDuration
			at = rec.At.Add(req.pause)
		}
	}

	return records
}

// toRecord returns the finished request. The time of a record is the end of its request.
func toRecord(rng *rand.Rand, u user, req request, start time.Time, loaded bool) activity.Record {
	m := modelByID(req.model)
	loaded = loaded || m.memory == 0
	t := requestTiming(rng, m, req, loaded)
	rec := activity.Record{
		At:              start.Add(t.total()).UTC(),
		Upstream:        m.upstream(),
		Listener:        activity.ListenerProxy,
		UserID:          u.id,
		UserName:        u.name,
		ClientID:        req.client,
		Model:           m.fullName(),
		Endpoint:        req.endpoint,
		Kind:            m.kind,
		Stream:          m.outputTPS > 0,
		Status:          http.StatusOK,
		Duration:        t.total(),
		LeaseDuration:   t.total(),
		HasUsage:        req.promptTokens > 0,
		InputTokens:     req.promptTokens,
		CacheReadTokens: req.cachedTokens,
		OutputTokens:    req.outputTokens,
	}
	if m.memory > 0 {
		rec.RuntimeState = "loaded"
		if !loaded {
			rec.RuntimeState = "unloaded"
		}
	}
	// Some requests wait for admission before they start. The lease
	// covers only the admitted part, so the queue wait is the difference.
	if wait := rng.Float64(); wait < 0.08 && t.total() > 2*time.Second {
		queueWait := time.Duration(600+rng.Int64N(1200)) * time.Millisecond
		rec.At = rec.At.Add(queueWait)
		rec.Duration += queueWait
	}

	if rec.Stream {
		rec.TTFT = t.firstToken()
		rec.DecodeSeconds = t.output.Seconds()
	}

	switch r := rng.Float64(); {
	case r < 0.008: // the user stopped the answer
		fail(&rec, 499, "client_canceled")
	case r < 0.011:
		fail(&rec, http.StatusBadGateway, "upstream_error")
	case r < 0.015:
		fail(&rec, http.StatusServiceUnavailable, "pool_busy")
		rec.Denied = true
		rec.Duration, rec.LeaseDuration = 0, 0
	}

	return rec
}

func fail(rec *activity.Record, status int, reason string) {
	rec.Status = status
	rec.Reason = reason
	rec.HasUsage = false
	rec.InputTokens, rec.CacheReadTokens, rec.OutputTokens = 0, 0, 0
	rec.TTFT, rec.DecodeSeconds = 0, 0
}

// refusedRequests returns the attempts of a user after they reached their budget.
func refusedRequests(u user, now time.Time) []activity.Record {
	h := u.habits[0]
	records := make([]activity.Record, 0, 4)
	for _, ago := range []time.Duration{18*time.Minute + 40*time.Second, 18 * time.Minute, 11 * time.Minute, 3 * time.Minute} {
		records = append(records, activity.Record{
			At:           now.Add(-ago).UTC(),
			Upstream:     modelByID(h.model).upstream(),
			Listener:     activity.ListenerProxy,
			UserID:       u.id,
			UserName:     u.name,
			ClientID:     h.client,
			Model:        modelByID(h.model).fullName(),
			Endpoint:     h.endpoint,
			Kind:         activity.KindChat,
			Status:       http.StatusTooManyRequests,
			Denied:       true,
			Reason:       "budget_exceeded",
			ReasonDetail: "Budget exceeded",
		})
	}

	return records
}
