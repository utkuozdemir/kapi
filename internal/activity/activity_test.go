package activity_test

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
)

func TestStoreRingWrapOrderAndLookup(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	store := activity.NewStore(3, func() time.Time { return now })

	require.Equal(t, 3, store.Capacity())
	require.Equal(t, 0, store.Count())
	require.Empty(t, store.Recent())

	ids := make([]uint64, 0, 5)
	for i := range 5 {
		rec := store.Record(activity.Record{
			UserID:   fmt.Sprintf("u%d", i),
			Model:    "m1",
			Status:   200,
			Upstream: "default",
		})
		ids = append(ids, rec.ID)
		require.Equal(t, uint64(i+1), rec.ID)
		require.Equal(t, now, rec.At)
	}

	require.Equal(t, 3, store.Count())

	recent := store.Recent()
	require.Len(t, recent, 3)
	require.Equal(t, uint64(5), recent[0].ID)
	require.Equal(t, uint64(4), recent[1].ID)
	require.Equal(t, uint64(3), recent[2].ID)

	_, ok := store.Get(ids[0])
	require.False(t, ok)
	_, ok = store.Get(ids[1])
	require.False(t, ok)
	_, ok = store.Get(0)
	require.False(t, ok)

	got, ok := store.Get(ids[3])
	require.True(t, ok)
	require.Equal(t, "u3", got.UserID)
}

func TestStoreConcurrentAccess(t *testing.T) {
	store := activity.NewStore(16, time.Now)

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 50 {
				rec := store.Record(activity.Record{
					UserID: fmt.Sprintf("u%d", g),
					Model:  fmt.Sprintf("m%d", i%3),
					Status: 200,
				})
				_, _ = store.Get(rec.ID)
				_ = store.Recent()
			}
		})
	}

	wg.Wait()
	require.Equal(t, 16, store.Count())
}

func TestStoreQueryFiltersSortAndCursors(t *testing.T) {
	base := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	store := activity.NewStore(10, func() time.Time { return base })

	empty := store.Query(activity.Query{})
	require.Equal(t, 0, empty.Total)
	require.Equal(t, 10, empty.Capacity)
	require.True(t, empty.OldestAt.IsZero())
	require.Empty(t, empty.Events)

	store.Record(activity.Record{
		At: base, UserID: "alice", ClientID: "alice_cli", Model: "m1",
		Endpoint: "/v1/chat/completions", Kind: activity.KindChat, Status: 200, Duration: 2 * time.Second,
	})
	store.Record(activity.Record{
		At: base.Add(time.Minute), UserID: "bob", ClientID: "bob_cli", Model: "m2",
		Endpoint: "/v1/embeddings", Kind: activity.KindEmbedding, Status: 200, Duration: 100 * time.Millisecond,
	})
	store.Record(activity.Record{
		At: base.Add(2 * time.Minute), UserID: "bob", ClientID: "bob_cli", Model: "m1",
		Endpoint: "/v1/chat/completions", Kind: activity.KindChat, Status: 503, Denied: true, Reason: "exclusive",
	})
	store.Record(activity.Record{
		At: base.Add(3 * time.Minute), UserID: "alice", ClientID: "alice_cli", Model: "m1",
		Endpoint: "/v1/chat/completions", Kind: activity.KindChat, Status: 502, Reason: "upstream_error",
		Duration: 5 * time.Second,
	})

	// All metadata and newest-first default.
	p := store.Query(activity.Query{Limit: 2})
	require.Equal(t, 4, p.Total)
	require.Equal(t, 1, p.Denied)
	require.Equal(t, 4, p.Matched)
	require.Equal(t, base, p.OldestAt)
	require.Len(t, p.Events, 2)
	require.Equal(t, uint64(4), p.Events[0].ID)
	require.Equal(t, uint64(3), p.Events[1].ID)
	require.Equal(t, uint64(3), p.NextBefore)

	// Cursor pagination via before.
	p2 := store.Query(activity.Query{Before: p.NextBefore, Limit: 2})
	require.Len(t, p2.Events, 2)
	require.Equal(t, uint64(2), p2.Events[0].ID)
	require.Equal(t, uint64(1), p2.Events[1].ID)
	require.Equal(t, uint64(0), p2.NextBefore)

	// Live tail cursor via after.
	tail := store.Query(activity.Query{After: 2})
	require.Len(t, tail.Events, 2)
	require.Equal(t, uint64(4), tail.Events[0].ID)
	require.Equal(t, uint64(3), tail.Events[1].ID)

	// Sort oldest and duration_desc.
	oldest := store.Query(activity.Query{Sort: activity.SortOldest})
	require.Equal(t, uint64(1), oldest.Events[0].ID)
	byDur := store.Query(activity.Query{Sort: activity.SortDurationDesc})
	require.Equal(t, uint64(4), byDur.Events[0].ID)
	require.Equal(t, uint64(1), byDur.Events[1].ID)

	// Filters.
	require.Equal(t, 2, store.Query(activity.Query{User: "alice"}).Matched)
	require.Equal(t, 1, store.Query(activity.Query{Client: "bob_cli", Kind: activity.KindEmbedding}).Matched)
	require.Equal(t, 1, store.Query(activity.Query{Model: "m2", Endpoint: "/v1/embeddings"}).Matched)
	require.Equal(t, 2, store.Query(activity.Query{Result: activity.ResultOK}).Matched)
	require.Equal(t, 1, store.Query(activity.Query{Result: activity.ResultDenied, Reason: "exclusive"}).Matched)
	require.Equal(t, 1, store.Query(activity.Query{Result: activity.ResultError, Reason: "upstream_error"}).Matched)
	require.Equal(
		t,
		2,
		store.Query(activity.Query{Since: base.Add(time.Minute), Until: base.Add(2 * time.Minute)}).Matched,
	)
}

func TestStoreDiskPersistenceWALAndSchemaVersion(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "nested", "events.db")
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	s1, err := activity.Open(activity.Options{
		Path:      dbPath,
		Retention: 7 * 24 * time.Hour,
		Now:       func() time.Time { return now },
	})
	require.NoError(t, err)

	// Disk mode defaults to unbounded row count (capacity == 0).
	require.Equal(t, 0, s1.Capacity())
	for i := range 120 {
		s1.Record(activity.Record{
			At:       now.Add(time.Duration(i) * time.Second),
			UserID:   "alice",
			UserName: "Alice",
			ClientID: "alice_cli",
			Model:    "m1",
			Endpoint: "/v1/chat/completions",
			Kind:     activity.KindChat,
			Status:   200,
			Upstream: "primary",
		})
	}
	require.Equal(t, 120, s1.Count())
	require.NoError(t, s1.Close())

	// Reopening preserves rows, continues IDs, and keeps WAL + the schema version.
	s2, err := activity.Open(activity.Options{
		Path: dbPath,
		Now:  func() time.Time { return now },
	})
	require.NoError(t, err)
	defer func() { _ = s2.Close() }()

	require.Equal(t, 120, s2.Count())
	rec := s2.Record(activity.Record{Upstream: "mac", UserID: "bob", Model: "mac/m2", Status: 200})
	require.Equal(t, uint64(121), rec.ID)
	got, ok := s2.Get(121)
	require.True(t, ok)
	require.Equal(t, "bob", got.UserID)
	require.Equal(t, "mac", got.Upstream)
	require.Equal(t, activity.KindChat, got.Kind)

	// Verify WAL mode and schema version directly.
	rawDB, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	defer func() { _ = rawDB.Close() }()

	var mode string
	require.NoError(t, rawDB.QueryRowContext(t.Context(), `PRAGMA journal_mode`).Scan(&mode))
	require.Equal(t, "wal", mode)

	var version int
	require.NoError(t, rawDB.QueryRowContext(t.Context(), `PRAGMA user_version`).Scan(&version))
	require.Equal(t, 7, version)
}

func TestStoreRetentionPruning(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	clock := now

	s, err := activity.Open(activity.Options{
		Path:      ":memory:",
		Capacity:  100,
		Retention: 24 * time.Hour,
		Now:       func() time.Time { return clock },
	})
	require.NoError(t, err)
	defer func() { _ = s.Close() }()

	s.Record(activity.Record{At: now.Add(-48 * time.Hour), UserID: "old", Status: 200})
	s.Record(activity.Record{At: now.Add(-2 * time.Hour), UserID: "recent", Status: 200})
	s.Flush()

	pruned, err := s.Prune()
	require.NoError(t, err)
	require.Equal(t, int64(1), pruned)
	require.Equal(t, 1, s.Count())

	clock = now.Add(48 * time.Hour)
	pruned, err = s.Prune()
	require.NoError(t, err)
	require.Equal(t, int64(1), pruned)
	require.Equal(t, 0, s.Count())

	// Retention == 0 disables pruning.
	noPrune, err := activity.Open(activity.Options{
		Path:      ":memory:",
		Retention: 0,
		Now:       func() time.Time { return clock },
	})
	require.NoError(t, err)
	defer func() { _ = noPrune.Close() }()
	noPrune.Record(activity.Record{At: now.Add(-365 * 24 * time.Hour), UserID: "ancient", Status: 200})
	pruned, err = noPrune.Prune()
	require.NoError(t, err)
	require.Equal(t, int64(0), pruned)
	require.Equal(t, 1, noPrune.Count())
}

func TestStoreRejectsNewerSchemaAndCorruptFile(t *testing.T) {
	dir := t.TempDir()

	// Newer schema version.
	newerPath := filepath.Join(dir, "newer.db")
	rawDB, err := sql.Open("sqlite", newerPath)
	require.NoError(t, err)
	_, err = rawDB.ExecContext(t.Context(), `PRAGMA user_version = 99`)
	require.NoError(t, err)
	require.NoError(t, rawDB.Close())

	_, err = activity.Open(activity.Options{Path: newerPath})
	require.Error(t, err)
	require.Contains(t, err.Error(), "newer than supported")

	// Corrupt file.
	corruptPath := filepath.Join(dir, "corrupt.db")
	require.NoError(t, os.WriteFile(corruptPath, []byte("not a sqlite database"), 0o600))
	_, err = activity.Open(activity.Options{Path: corruptPath})
	require.Error(t, err)
}

func TestStoreReportsErrorWithoutBlocking(t *testing.T) {
	var errCount atomic.Int64
	s, err := activity.Open(activity.Options{
		Path: ":memory:",
		OnError: func(op string) {
			if op == "enqueue" {
				errCount.Add(1)
			}
		},
	})
	require.NoError(t, err)
	require.NoError(t, s.Close())

	// Calling Record after Close must not block or panic, and must report an error.
	rec := s.Record(activity.Record{UserID: "alice", Status: 200})
	require.Equal(t, uint64(1), rec.ID)
	require.Equal(t, int64(1), errCount.Load())

	// Double Close is idempotent.
	require.NoError(t, s.Close())
}

func TestStoreQueryScopeSummaryToUser(t *testing.T) {
	now := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	s := activity.NewStore(100, func() time.Time { return now })
	t.Cleanup(func() { _ = s.Close() })

	s.Record(activity.Record{At: now.Add(-10 * time.Hour), UserID: "alice", Status: 200})
	s.Record(activity.Record{At: now.Add(-9 * time.Hour), UserID: "alice", Status: 503, Denied: true})
	s.Record(activity.Record{At: now.Add(-2 * time.Hour), UserID: "bob", Status: 200})

	page := s.Query(activity.Query{
		User:               "bob",
		ScopeSummaryToUser: true,
	})
	require.Equal(t, 1, page.Total)
	require.Equal(t, 0, page.Denied)
	require.Equal(t, now.Add(-2*time.Hour), page.OldestAt)
	require.Len(t, page.Events, 1)
	require.Equal(t, "bob", page.Events[0].UserID)
}

func TestLoadActiveTimeBuckets(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 30, 0, time.UTC)
	s := activity.NewStore(100, func() time.Time { return now })
	t.Cleanup(func() { _ = s.Close() })

	s.Record(activity.Record{At: now.Add(-6 * time.Hour), UserID: "bob", Status: 200, Duration: 10 * time.Second})
	s.Record(activity.Record{At: now.Add(-2 * time.Minute), UserID: "bob", Status: 200, Duration: 12 * time.Second})
	s.Record(
		activity.Record{
			At:       now.Add(-2*time.Minute + 15*time.Second),
			UserID:   "bob",
			Status:   200,
			Duration: 8 * time.Second,
		},
	)
	s.Record(
		activity.Record{
			At:       now.Add(-1 * time.Minute),
			UserID:   "bob",
			Status:   429,
			Denied:   true,
			Duration: 30 * time.Second,
		},
	)
	s.Record(activity.Record{At: now.Add(-1 * time.Minute), UserID: "alice", Status: 200, Duration: 0})
	s.Record(activity.Record{At: now.Add(-1 * time.Minute), UserID: "alice", Status: 200, Duration: 5 * time.Second})

	buckets, err := s.LoadActiveTimeBuckets(t.Context(), now.Add(-5*time.Hour))
	require.NoError(t, err)
	require.Len(t, buckets, 2)
	require.Equal(t, "alice", buckets[0].UserID)
	require.Equal(t, int64(5*time.Second), buckets[0].DurationNs)
	require.Equal(t, "bob", buckets[1].UserID)
	require.Equal(t, int64(20*time.Second), buckets[1].DurationNs)
}

func TestMigrationV2AndReasonDetail(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v1.db")
	db, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `
		CREATE TABLE request_events (
			id INTEGER PRIMARY KEY,
			at_unix_ns INTEGER NOT NULL,
			upstream TEXT NOT NULL DEFAULT 'default',
			listener TEXT NOT NULL DEFAULT '',
			user_id TEXT NOT NULL DEFAULT '',
			user_name TEXT NOT NULL DEFAULT '',
			client_id TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '',
			endpoint TEXT NOT NULL DEFAULT '',
			kind TEXT NOT NULL DEFAULT 'chat',
			stream INTEGER NOT NULL DEFAULT 0,
			status INTEGER NOT NULL DEFAULT 0,
			denied INTEGER NOT NULL DEFAULT 0,
			reason TEXT NOT NULL DEFAULT '',
			duration_ns INTEGER NOT NULL DEFAULT 0,
			ttft_ns INTEGER NOT NULL DEFAULT 0,
			decode_seconds REAL NOT NULL DEFAULT 0,
			has_usage INTEGER NOT NULL DEFAULT 0,
			input_tokens INTEGER NOT NULL DEFAULT 0,
			cache_read_tokens INTEGER NOT NULL DEFAULT 0,
			output_tokens INTEGER NOT NULL DEFAULT 0
		);
		INSERT INTO request_events (id, at_unix_ns, user_id, user_name, status, denied, reason)
		VALUES (1, 1700000000000000000, 'bob', 'Bob', 503, 1, 'exclusive');
		PRAGMA user_version = 1;
	`)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	store, err := activity.Open(activity.Options{Path: dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	// Legacy v1 row stays readable with empty ReasonDetail.
	oldRec, ok := store.Get(1)
	require.True(t, ok)
	require.Equal(t, "exclusive", oldRec.Reason)
	require.Empty(t, oldRec.ReasonDetail)

	// New row persists ReasonDetail and truncates to 256 runes.
	longDetail := strings.Repeat("é", 300)
	recorded := store.Record(activity.Record{
		UserID:       "bob",
		UserName:     "Bob",
		Status:       503,
		Denied:       true,
		Reason:       "exclusive",
		ReasonDetail: "  " + longDetail + "  ",
	})
	store.Flush()

	got, ok := store.Get(recorded.ID)
	require.True(t, ok)
	require.Len(t, []rune(got.ReasonDetail), 256)
	require.Empty(t, got.RuntimeState)

	// Migration v3 persists normalized RuntimeState and drops unknown values.
	coldRec := store.Record(activity.Record{
		UserID:       "bob",
		UserName:     "Bob",
		Status:       200,
		RuntimeState: "Unloaded",
	})
	badRec := store.Record(activity.Record{
		UserID:       "bob",
		UserName:     "Bob",
		Status:       200,
		RuntimeState: "weird",
	})
	store.Flush()

	gotCold, ok := store.Get(coldRec.ID)
	require.True(t, ok)
	require.Equal(t, "unloaded", gotCold.RuntimeState)
	gotBad, ok := store.Get(badRec.ID)
	require.True(t, ok)
	require.Empty(t, gotBad.RuntimeState)
}

func TestMigrationV6RenamesReasons(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v5.db")
	store, err := activity.Open(activity.Options{Path: dbPath})
	require.NoError(t, err)
	for _, reason := range []string{"server_busy", "request_aborted", "exclusive"} {
		store.Record(activity.Record{Upstream: "mac", Reason: reason})
	}
	require.NoError(t, store.Close())

	db, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `PRAGMA user_version = 5`)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	store, err = activity.Open(activity.Options{Path: dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	for i, want := range []string{"pool_busy", "request_canceled", "exclusive"} {
		rec, ok := store.Get(uint64(i + 1))
		require.True(t, ok)
		require.Equal(t, want, rec.Reason)
	}
}

func TestMigrationV5ChangesModelsToFullNames(t *testing.T) {
	for _, oldUpstreamID := range []string{"mac", ""} {
		t.Run("old upstream "+oldUpstreamID, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "v4.db")
			store, err := activity.Open(activity.Options{Path: dbPath})
			require.NoError(t, err)
			for _, rec := range []activity.Record{
				{Upstream: "default", Model: "org/qwen"},
				{Upstream: "images", Model: "flux"},
				{Upstream: "default", Model: "unknown"},
				{Upstream: "default"},
			} {
				store.Record(rec)
			}
			require.NoError(t, store.Close())

			db, err := sql.Open("sqlite", dbPath)
			require.NoError(t, err)
			_, err = db.ExecContext(t.Context(), `PRAGMA user_version = 4`)
			require.NoError(t, err)
			require.NoError(t, db.Close())

			want := []string{"mac/org/qwen", "images/flux", "unknown", ""}
			if oldUpstreamID == "" {
				want[0] = "default/org/qwen"
			}

			// The second start finds the new version and changes nothing.
			for range 2 {
				store, err = activity.Open(activity.Options{Path: dbPath, OldUpstreamID: oldUpstreamID})
				require.NoError(t, err)
				for i, model := range want {
					rec, ok := store.Get(uint64(i + 1))
					require.True(t, ok)
					require.Equal(t, model, rec.Model)
				}
				rec, _ := store.Get(4)
				require.Equal(t, cmp.Or(oldUpstreamID, "default"), rec.Upstream)
				require.NoError(t, store.Close())
			}
		})
	}
}

func TestStoreRichUsage(t *testing.T) {
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	s := activity.NewStore(200, func() time.Time { return now })
	t.Cleanup(func() { _ = s.Close() })

	s.Record(activity.Record{
		At:              now.Add(-2 * time.Hour),
		Upstream:        "mac-studio",
		UserID:          "bob",
		UserName:        "Bob",
		ClientID:        "bob_cli",
		Model:           "qwen",
		Endpoint:        "/v1/chat/completions",
		Kind:            activity.KindChat,
		Stream:          true,
		Status:          200,
		RuntimeState:    "loaded",
		Duration:        4 * time.Second,
		TTFT:            200 * time.Millisecond,
		DecodeSeconds:   3.8,
		HasUsage:        true,
		InputTokens:     2000,
		CacheReadTokens: 1500,
		OutputTokens:    190,
	})
	s.Record(activity.Record{
		At:              now.Add(-1 * time.Hour),
		Upstream:        "mac-studio",
		UserID:          "bob",
		UserName:        "Bob",
		ClientID:        "bob_key_1",
		Model:           "qwen",
		Endpoint:        "/v1/messages",
		Kind:            activity.KindChat,
		Stream:          true,
		Status:          200,
		RuntimeState:    "unloaded",
		Duration:        12 * time.Second,
		TTFT:            6000 * time.Millisecond,
		DecodeSeconds:   6.0,
		HasUsage:        true,
		InputTokens:     4000,
		CacheReadTokens: 500,
		OutputTokens:    300,
	})
	s.Record(activity.Record{
		At:       now.Add(-30 * time.Minute),
		Upstream: "mac-studio",
		UserID:   "bob",
		UserName: "Bob",
		ClientID: "bob_cli",
		Model:    "qwen",
		Endpoint: "/v1/chat/completions",
		Kind:     activity.KindChat,
		Status:   502,
		Reason:   "upstream_error",
		Duration: 500 * time.Millisecond,
	})
	s.Flush()

	rep := s.Usage(activity.UsageQuery{
		Since:           now.Add(-6 * time.Hour),
		Until:           now,
		GroupBy:         activity.GroupByEndpoint,
		User:            "bob",
		TZOffsetMinutes: 60,
	})
	require.Equal(t, int64(3), rep.Summary.Requests)
	require.Equal(t, int64(2), rep.Summary.StreamRequests)
	require.Equal(t, int64(1), rep.Summary.ColdStarts)
	require.InDelta(t, 200.0, rep.Summary.WarmTTFTP50Ms, 0.1)
	require.InDelta(t, 6000.0, rep.Summary.ColdTTFTP50Ms, 0.1)
	require.Len(t, rep.Clients, 2)
	require.Len(t, rep.Endpoints, 2)
	require.Len(t, rep.Upstreams, 1)
	require.Len(t, rep.Errors, 1)
	require.Equal(t, "upstream_error", rep.Errors[0].Reason)
	require.Equal(t, 502, rep.Errors[0].Status)
	require.Len(t, rep.Heatmap, 168)
	require.NotNil(t, rep.Records)
	require.Equal(t, 1, rep.Records.ActiveDays)
	require.Equal(t, int64(4000), rep.Records.LargestInputTokens)
	require.Len(t, rep.Models, 1)
	require.Equal(t, int64(4000), rep.Models[0].InputMax)
	require.Equal(t, int64(1), rep.Models[0].ColdStarts)

	// Synthetic reason filter matches legacy HTTP 502 events with empty stored reason.
	s.Record(activity.Record{
		At:       now.Add(-15 * time.Minute),
		Upstream: "mac-studio",
		UserID:   "bob",
		UserName: "Bob",
		ClientID: "bob_cli",
		Model:    "qwen",
		Endpoint: "/v1/chat/completions",
		Kind:     activity.KindChat,
		Status:   502,
		Duration: 200 * time.Millisecond,
	})
	s.Flush()
	filtered := s.Query(activity.Query{Reason: "upstream_error"})
	require.Equal(t, 2, filtered.Matched)
}

func TestLoadActiveTimeBucketsUsesLeaseDurationAndExactReset(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s, err := activity.Open(activity.Options{
		Path:     ":memory:",
		Capacity: 100,
		Now:      func() time.Time { return base },
	})
	require.NoError(t, err)
	defer func() { _ = s.Close() }()
	require.False(t, s.IsDisk())

	// Pre-reset event in the same minute should be filtered out.
	s.Record(activity.Record{
		At:            base.Add(10 * time.Second),
		UserID:        "bob",
		ClientID:      "bob_cli",
		Model:         "m1",
		Endpoint:      "/v1/chat/completions",
		Kind:          activity.KindChat,
		Status:        200,
		Duration:      30 * time.Second,
		LeaseDuration: 5 * time.Second,
	})
	// Post-reset event in the same minute should be kept with LeaseDuration (not end-to-end Duration).
	s.Record(activity.Record{
		At:            base.Add(40 * time.Second),
		UserID:        "bob",
		ClientID:      "bob_cli",
		Model:         "m1",
		Endpoint:      "/v1/chat/completions",
		Kind:          activity.KindChat,
		Status:        200,
		Duration:      25 * time.Second,
		LeaseDuration: 7 * time.Second,
	})
	s.Flush()

	buckets, err := s.LoadActiveTimeBuckets(t.Context(), base, map[string]time.Time{
		"bob": base.Add(20 * time.Second),
	})
	require.NoError(t, err)
	require.Len(t, buckets, 1)
	require.True(t, buckets[0].ResetFiltered)
	require.Equal(t, int64(7*time.Second), buckets[0].DurationNs)
}

func TestStoreRoundTripsLeaseDuration(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s, err := activity.Open(activity.Options{Path: ":memory:", Capacity: 10, Now: func() time.Time { return now }})
	require.NoError(t, err)
	defer func() { _ = s.Close() }()
	s.Record(activity.Record{
		UserID: "bob", Status: 200,
		Duration: 5 * time.Second, LeaseDuration: 3 * time.Second,
	})
	s.Flush()
	rec, ok := s.Get(s.Query(activity.Query{}).Events[0].ID)
	require.True(t, ok)
	require.Equal(t, 5*time.Second, rec.Duration)
	require.Equal(t, 3*time.Second, rec.LeaseDuration)
}

func TestLoadActiveTimeBucketsClipsResetCrossingLease(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s, err := activity.Open(activity.Options{
		Path:     ":memory:",
		Capacity: 100,
		Now:      func() time.Time { return base },
	})
	require.NoError(t, err)
	defer func() { _ = s.Close() }()

	// Request started at +0s, reset happened at +20s, request finished at +30s (30s lease).
	// Only the 10s elapsed after the reset should count toward the post-reset budget.
	s.Record(activity.Record{
		At:            base.Add(30 * time.Second),
		UserID:        "bob",
		ClientID:      "bob_cli",
		Model:         "m1",
		Endpoint:      "/v1/chat/completions",
		Kind:          activity.KindChat,
		Status:        200,
		Duration:      30 * time.Second,
		LeaseDuration: 30 * time.Second,
	})
	s.Flush()

	buckets, err := s.LoadActiveTimeBuckets(t.Context(), base, map[string]time.Time{
		"bob": base.Add(20 * time.Second),
	})
	require.NoError(t, err)
	require.Len(t, buckets, 1)
	require.True(t, buckets[0].ResetFiltered)
	require.Equal(t, int64(10*time.Second), buckets[0].DurationNs)
}

func TestStoreDiskWALConcurrentReadsAndCancellation(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "wal-concurrent.db")
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	s, err := activity.Open(activity.Options{
		Path:     dbPath,
		Capacity: 1000,
		Now:      func() time.Time { return now },
	})
	require.NoError(t, err)

	for i := range 50 {
		s.Record(activity.Record{
			At:           now.Add(-time.Duration(i) * time.Minute),
			UserID:       "alice",
			UserName:     "Alice",
			ClientID:     "alice_cli",
			Model:        "mac/m1",
			Endpoint:     "/v1/chat/completions",
			Kind:         activity.KindChat,
			Status:       200,
			InputTokens:  100,
			OutputTokens: 50,
			HasUsage:     true,
		})
	}
	s.Flush()

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 10 {
				p := s.QueryContext(t.Context(), activity.Query{User: "alice", Limit: 20})
				require.Len(t, p.Events, 20)
				rep := s.UsageContext(t.Context(), activity.UsageQuery{
					Since: now.Add(-2 * time.Hour),
					Until: now.Add(time.Minute),
				})
				require.GreaterOrEqual(t, rep.Summary.Requests, int64(50))
			}
		})
	}
	wg.Go(func() {
		for i := range 20 {
			s.Record(activity.Record{
				At:       now.Add(time.Duration(i) * time.Second),
				UserID:   "bob",
				ClientID: "bob_cli",
				Model:    "mac/m1",
				Endpoint: "/v1/chat/completions",
				Kind:     activity.KindChat,
				Status:   200,
			})
		}
	})
	wg.Wait()

	// Already-canceled context returns promptly without blocking.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	_ = s.QueryContext(canceledCtx, activity.Query{Limit: 10})
	_ = s.UsageContext(canceledCtx, activity.UsageQuery{Since: now.Add(-time.Hour), Until: now})

	require.NoError(t, s.Close())
}

func TestStoreDiskRelativePathPersistence(t *testing.T) {
	t.Chdir(t.TempDir())
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	for _, relPath := range []string{
		"events.db",
		filepath.Join("data", "events.db"),
		"./sub/events.db",
		filepath.Join("dir with space", "events#1.db"),
	} {
		t.Run(relPath, func(t *testing.T) {
			s1, err := activity.Open(activity.Options{
				Path: relPath,
				Now:  func() time.Time { return now },
			})
			require.NoError(t, err)
			require.True(t, s1.IsDisk())

			rec := s1.Record(activity.Record{
				At:       now,
				UserID:   "alice",
				ClientID: "alice_cli",
				Model:    "mac/m1",
				Endpoint: "/v1/chat/completions",
				Kind:     activity.KindChat,
				Status:   200,
			})
			got, ok := s1.Get(rec.ID)
			require.True(t, ok)
			require.Equal(t, "alice", got.UserID)
			require.Equal(t, 1, s1.Query(activity.Query{User: "alice"}).Matched)
			require.NoError(t, s1.Close())

			// Reopening via the same relative path preserves persisted rows.
			s2, err := activity.Open(activity.Options{
				Path: relPath,
				Now:  func() time.Time { return now },
			})
			require.NoError(t, err)
			require.Equal(t, 1, s2.Count())
			require.NoError(t, s2.Close())
		})
	}
}
